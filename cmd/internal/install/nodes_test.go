package install

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	helmcommon "helm.sh/helm/v4/pkg/release/common"
	helmrelease "helm.sh/helm/v4/pkg/release/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/team-loco/loco/internal/platformrelease"
)

const (
	testNode      = "worker-1"
	otherNode     = "worker-2"
	enabledValue  = "enabled"
	sysctlSetting = "user.max_user_namespaces"
)

func TestNodesAreCheckedOncePerKind(t *testing.T) {
	cluster := connect(t)
	addNode(t, cluster, testNode, "Talos", nil)
	addNode(t, cluster, otherNode, "Talos", nil)
	addNode(t, cluster, "ubuntu", "Ubuntu", nil)
	addNode(t, cluster, "cordoned", "Debian", func(node *corev1.Node) { node.Spec.Unschedulable = true })
	addNode(t, cluster, "tainted", "Flatcar", func(node *corev1.Node) {
		node.Spec.Taints = []corev1.Taint{{
			Key: "node-role.kubernetes.io/control-plane", Effect: corev1.TaintEffectNoSchedule,
		}}
	})
	result := checkNodes(t.Context(), cluster)

	pods := testPods(t, cluster, 2)
	names := map[string]bool{}
	for _, pod := range pods {
		require.False(t, *pod.Spec.HostUsers)
		require.False(t, pod.Spec.Containers[0].Resources.Limits.Cpu().IsZero())
		require.False(t, pod.Spec.Containers[0].Resources.Limits.Memory().IsZero())
		for _, name := range allowedNodes(&pod) {
			names[name] = true
		}
		setCondition(t, cluster, &pod, corev1.PodReadyToStartContainers, corev1.ConditionTrue, "")
	}
	require.Equal(t, map[string]bool{testNode: true, otherNode: true, "ubuntu": true}, names)
	require.NoError(t, <-result)
	requireDeleted(t, cluster)
}

func TestNodeCheckNamesTheNodeAndTheCause(t *testing.T) {
	for _, test := range []struct {
		name    string
		prepare func(*testing.T, *Cluster, *corev1.Pod)
		want    []string
		// absent is advice the error must not give.
		absent string
	}{
		{"user namespaces are off", func(t *testing.T, c *Cluster, pod *corev1.Pod) {
			t.Helper()
			bind(t, c, pod, testNode)
			refuse(t, c, pod, "failed to start noop process for unshare: no space left on device")
		}, []string{"node worker-1 cannot start", sysctlSetting, "no space left on device"}, "in time"},
		{"the runtime has no user namespaces", func(t *testing.T, c *Cluster, pod *corev1.Pod) {
			t.Helper()
			bind(t, c, pod, testNode)
			refuse(t, c, pod, "can't set `spec.hostUsers: false`, runtime does not support user namespaces")
		}, []string{"node worker-1 cannot start", "containerd 2.0"}, "in time"},
		{"the network plugin fails", func(t *testing.T, c *Cluster, pod *corev1.Pod) {
			t.Helper()
			bind(t, c, pod, testNode)
			refuse(t, c, pod, "failed to setup network for sandbox")
		}, []string{"node worker-1 did not start", "failed to setup network for sandbox"}, sysctlSetting},
		{"no node has room", func(t *testing.T, c *Cluster, pod *corev1.Pod) {
			t.Helper()
			setCondition(t, c, pod, corev1.PodScheduled, corev1.ConditionFalse, "0/1 nodes: Too many pods")
		}, []string{"no node took the test Pod", "Too many pods"}, sysctlSetting},
	} {
		t.Run(test.name, func(t *testing.T) {
			cluster := connect(t)
			addNode(t, cluster, testNode, "Talos", nil)
			cluster.nodeCheckTimeout = 5 * time.Second
			result := checkNodes(t.Context(), cluster)
			test.prepare(t, cluster, &testPods(t, cluster, 1)[0])

			err := <-result
			for _, want := range test.want {
				require.ErrorContains(t, err, want)
			}
			require.NotContains(t, err.Error(), test.absent)
			requireDeleted(t, cluster)
		})
	}
}

func TestEachNodeKindGetsItsOwnResult(t *testing.T) {
	const unshare = "failed to start noop process for unshare"
	for _, test := range []struct {
		name    string
		refused []string
	}{
		{"one refused", []string{testNode}},
		{"both refused", []string{testNode, otherNode}},
	} {
		t.Run(test.name, func(t *testing.T) {
			cluster := connect(t)
			addNode(t, cluster, testNode, "Talos", nil)
			addNode(t, cluster, otherNode, "Ubuntu", nil)
			cluster.nodeCheckTimeout = 5 * time.Second
			result := checkNodes(t.Context(), cluster)
			for _, pod := range testPods(t, cluster, 2) {
				node := allowedNodes(&pod)[0]
				bind(t, cluster, &pod, node)
				if slices.Contains(test.refused, node) {
					refuse(t, cluster, &pod, unshare+" on "+node)
					continue
				}
				current, err := cluster.client.CoreV1().Pods(pod.Namespace).
					Get(t.Context(), pod.Name, metav1.GetOptions{})
				require.NoError(t, err)
				setCondition(t, cluster, current, corev1.PodReadyToStartContainers, corev1.ConditionTrue, "")
			}

			err := <-result
			for _, node := range test.refused {
				require.ErrorContains(t, err, "node "+node+" cannot start")
				require.ErrorContains(t, err, unshare+" on "+node)
			}
			require.Equal(t, len(test.refused), strings.Count(err.Error(), "\n")+1, err)
		})
	}
}

func TestNodeCheckLeavesAnotherRunsPods(t *testing.T) {
	cluster := connect(t)
	addNode(t, cluster, testNode, "Talos", nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := checkNodes(ctx, cluster)
	other := testPods(t, cluster, 1)[0]
	second := checkNodes(t.Context(), cluster)
	for _, pod := range testPods(t, cluster, 2) {
		if pod.Name != other.Name {
			setCondition(t, cluster, &pod, corev1.PodReadyToStartContainers, corev1.ConditionTrue, "")
		}
	}
	require.NoError(t, <-second)
	left := testPods(t, cluster, 1)[0]
	require.Equal(t, other.Name, left.Name)
	require.Nil(t, left.DeletionTimestamp)
	cancel()
	require.ErrorIs(t, <-first, context.Canceled)
}

func TestNodeCheckSaysWhenNoNodeTakesApps(t *testing.T) {
	cluster := connect(t)
	addNode(t, cluster, testNode, "Talos", func(node *corev1.Node) { node.Spec.Unschedulable = true })
	var reported []string
	require.NoError(t, cluster.CheckNodes(t.Context(), worker(), func(message string) {
		reported = append(reported, message)
	}))
	require.Len(t, reported, 1)
	require.Contains(t, reported[0], "No node accepts apps yet")
}

func TestInterruptedNodeCheckDeletesItsPods(t *testing.T) {
	cluster := connect(t)
	addNode(t, cluster, testNode, "Talos", nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := checkNodes(ctx, cluster)
	testPods(t, cluster, 1)
	cancel()
	require.ErrorIs(t, <-result, context.Canceled)
	requireDeleted(t, cluster)
}

func TestNodesAreNotCheckedWithoutAWorkerToInstall(t *testing.T) {
	cluster := connect(t)
	addNode(t, cluster, testNode, "Talos", nil)
	unexpected := func(message string) { t.Error("the check ran: " + message) }
	require.NoError(t, cluster.CheckNodes(t.Context(), controlPlane(), unexpected))

	require.NoError(t, helm(t, cluster).Releases.Create(&helmrelease.Release{
		Name: Worker, Namespace: platformrelease.Namespace, Version: 1,
		Info: &helmrelease.Info{Status: helmcommon.StatusDeployed},
	}))
	require.NoError(t, cluster.CheckNodes(t.Context(), worker(), unexpected))
}

func TestCheckRefusesAnotherMetricsAPI(t *testing.T) {
	cluster := connect(t)
	service := object(t, `
apiVersion: apiregistration.k8s.io/v1
kind: APIService
metadata: {name: v1beta1.metrics.k8s.io}
spec:
  group: metrics.k8s.io
  version: v1beta1
  groupPriorityMinimum: 100
  versionPriority: 100
  insecureSkipTLSVerify: true
  service: {name: metrics-server, namespace: kube-system}
`)
	client := cluster.dynamic.Resource(apiServiceResource)
	service, err := client.Create(t.Context(), service, metav1.CreateOptions{})
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, client.Delete(context.Background(), service.GetName(), metav1.DeleteOptions{}))
	})
	release, directory := publish(t, firstVersion, nil), worker()
	require.ErrorContains(t, cluster.Check(t.Context(), directory, release), "metrics-server.enabled: false")

	directory.Values[Worker]["metrics-server"] = map[string]any{enabledValue: false}
	require.NoError(t, cluster.Check(t.Context(), directory, release))

	service, err = client.Get(t.Context(), service.GetName(), metav1.GetOptions{})
	require.NoError(t, err)
	service.SetAnnotations(map[string]string{
		"meta.helm.sh/release-name": Worker, "meta.helm.sh/release-namespace": platformrelease.Namespace,
	})
	_, err = client.Update(t.Context(), service, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.NoError(t, cluster.Check(t.Context(), worker(), release))
}

func TestUnreadyMetricsServerNamesTheSetting(t *testing.T) {
	cluster := connect(t)
	pods := cluster.client.CoreV1().Pods(platformrelease.Namespace)
	pod := nodeCheckPod([]string{testNode}, nil)
	pod.Spec.Containers[0].Name = metricsServer
	pod, err := pods.Create(t.Context(), pod, metav1.CreateOptions{})
	require.NoError(t, err)
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name: metricsServer, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
	}}
	pod, err = pods.UpdateStatus(t.Context(), pod, metav1.UpdateOptions{})
	require.NoError(t, err)
	err = cluster.unready(t.Context(), controlPlaneStep(t))
	require.ErrorContains(t, err, "container metrics-server is not ready")
	require.ErrorContains(t, err, "metrics-server.args: [--kubelet-insecure-tls]")

	pod.Status.ContainerStatuses[0].Ready = true
	_, err = pods.UpdateStatus(t.Context(), pod, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.NoError(t, cluster.unready(t.Context(), controlPlaneStep(t)))
}

func worker() Directory {
	values := map[string]any{globalKey: map[string]any{
		regionKey: "us-ca-1", "domain": map[string]any{"apps": []any{"apps.loco.test"}},
	}}
	return Directory{Name: workerDirectory, Values: map[string]map[string]any{Worker: values}}
}

func addNode(t *testing.T, cluster *Cluster, name, image string, change func(*corev1.Node)) {
	t.Helper()
	nodes := cluster.client.CoreV1().Nodes()
	node, err := nodes.Create(t.Context(), &corev1.Node{
		Name: name, Labels: map[string]string{corev1.LabelOSStable: "linux"},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, nodes.Delete(context.Background(), name, metav1.DeleteOptions{}))
	})
	// The API server taints a new node as not ready.
	node.Spec.Taints = nil
	if change != nil {
		change(node)
	}
	node, err = nodes.Update(t.Context(), node, metav1.UpdateOptions{})
	require.NoError(t, err)
	node.Status.NodeInfo.OSImage = image
	_, err = nodes.UpdateStatus(t.Context(), node, metav1.UpdateOptions{})
	require.NoError(t, err)
}

func checkNodes(ctx context.Context, cluster *Cluster) <-chan error {
	result := make(chan error, 1)
	go func() { result <- cluster.CheckNodes(ctx, worker(), func(string) {}) }()
	return result
}

// testPods waits for the check to create count Pods, and removes what the missing kubelet leaves of them.
func testPods(t *testing.T, cluster *Cluster, count int) []corev1.Pod {
	t.Helper()
	pods := cluster.client.CoreV1().Pods(metav1.NamespaceDefault)
	all := metav1.ListOptions{LabelSelector: nodeCheckLabel}
	var found []corev1.Pod
	require.Eventually(t, func() bool {
		list, err := pods.List(t.Context(), all)
		if err != nil {
			return false
		}
		found = list.Items
		return len(found) == count
	}, 10*time.Second, 50*time.Millisecond)
	t.Cleanup(func() {
		require.NoError(t, pods.DeleteCollection(
			context.Background(), metav1.DeleteOptions{GracePeriodSeconds: new(int64(0))}, all))
	})
	return found
}

func requireDeleted(t *testing.T, cluster *Cluster) {
	t.Helper()
	list, err := cluster.client.CoreV1().Pods(metav1.NamespaceDefault).
		List(t.Context(), metav1.ListOptions{LabelSelector: nodeCheckLabel})
	require.NoError(t, err)
	for _, pod := range list.Items {
		require.NotNil(t, pod.DeletionTimestamp, pod.Name)
	}
}

// allowedNodes are the nodes a test Pod may run on.
func allowedNodes(pod *corev1.Pod) []string {
	terms := pod.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms
	names := make([]string, 0, len(terms))
	for _, term := range terms {
		names = append(names, term.MatchFields[0].Values[0])
	}
	return names
}

func bind(t *testing.T, cluster *Cluster, pod *corev1.Pod, node string) {
	t.Helper()
	require.NoError(t, cluster.client.CoreV1().Pods(pod.Namespace).Bind(t.Context(), &corev1.Binding{
		Name: pod.Name, Target: corev1.ObjectReference{Kind: "Node", Name: node},
	}, metav1.CreateOptions{}))
}

func refuse(t *testing.T, cluster *Cluster, pod *corev1.Pod, message string) {
	t.Helper()
	_, err := cluster.client.CoreV1().Events(pod.Namespace).Create(t.Context(), &corev1.Event{
		Name: pod.Name, Reason: "FailedCreatePodSandBox", Message: message,
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name, UID: pod.UID},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
}

func setCondition(
	t *testing.T,
	cluster *Cluster,
	pod *corev1.Pod,
	kind corev1.PodConditionType,
	status corev1.ConditionStatus,
	message string,
) {
	t.Helper()
	pod.Status.Conditions = []corev1.PodCondition{{Type: kind, Status: status, Message: message}}
	_, err := cluster.client.CoreV1().Pods(pod.Namespace).UpdateStatus(t.Context(), pod, metav1.UpdateOptions{})
	require.NoError(t, err)
}

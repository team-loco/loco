package install

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/team-loco/loco/internal/platformrelease"
)

const (
	nodeCheckLabel    = "platform.loco.io/node-check"
	nodeCheckTimeout  = time.Minute
	nodeCheckInterval = time.Second
	nodeCheckIDLength = 8

	userNamespacesHelp = "set the sysctl user.max_user_namespaces to 11255 on every node, on Talos in machine.sysctls " +
		"or, from v1.14, in a SysctlConfig document; nodes also need Linux 6.3 and containerd 2.0 or CRI-O 1.25, or newer"
)

// CheckNodes fails when a node cannot start a Pod in its own user namespace, as every app runs. It starts one Pod
// per combination of OS image, kernel and container runtime, and deletes them. It reports what it checks, and does
// nothing without a worker to install or once one was installed.
func (c *Cluster) CheckNodes(ctx context.Context, directory Directory, report func(string)) (err error) {
	if directory.Values[Worker] == nil {
		return nil
	}
	chart, _ := platformrelease.Lookup(Worker)
	installed, err := c.finished(Step{chart})
	if err != nil || installed {
		return err
	}
	kinds, err := c.nodeKinds(ctx)
	if err != nil {
		return err
	}
	if len(kinds) == 0 {
		report("No node accepts apps yet, so install did not check whether nodes can run them")
		return nil
	}
	report("Checking that the nodes can run apps")
	client := c.client.CoreV1().Pods(metav1.NamespaceDefault)
	// Another run's Pods carry another value.
	labels := map[string]string{nodeCheckLabel: rand.String(nodeCheckIDLength)}
	selector := metav1.FormatLabelSelector(metav1.SetAsLabelSelector(labels))
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), diagnoseTimeout)
		defer cancel()
		if deleteErr := client.DeleteCollection(
			cleanup, metav1.DeleteOptions{}, metav1.ListOptions{LabelSelector: selector},
		); deleteErr != nil {
			err = errors.Join(err, fmt.Errorf("delete the test Pods labeled %s: %w", selector, deleteErr))
		}
	}()
	var names []string
	for _, nodes := range kinds {
		pod, createErr := client.Create(ctx, nodeCheckPod(nodes, labels), metav1.CreateOptions{})
		if createErr != nil {
			return fmt.Errorf("create a test Pod: %w", createErr)
		}
		names = append(names, pod.Name)
	}
	problems := make([]error, len(names))
	var waiting sync.WaitGroup
	for index, name := range names {
		waiting.Go(func() { problems[index] = c.awaitSandbox(ctx, name) })
	}
	waiting.Wait()
	if ctx.Err() != nil {
		return fmt.Errorf("the check of the nodes was interrupted: %w", ctx.Err())
	}
	return errors.Join(problems...)
}

// nodeKinds groups the names of the Linux nodes that take app Pods by OS image, kernel and container runtime.
func (c *Cluster) nodeKinds(ctx context.Context) (map[[3]string][]string, error) {
	nodes, err := c.client.CoreV1().Nodes().
		List(ctx, metav1.ListOptions{LabelSelector: corev1.LabelOSStable + "=linux"})
	if err != nil {
		return nil, fmt.Errorf("list the nodes: %w", err)
	}
	kinds := map[[3]string][]string{}
	for _, node := range nodes.Items {
		tainted := slices.ContainsFunc(node.Spec.Taints, func(taint corev1.Taint) bool {
			return taint.Effect != corev1.TaintEffectPreferNoSchedule
		})
		if node.Spec.Unschedulable || tainted {
			continue
		}
		info := node.Status.NodeInfo
		kind := [3]string{info.OSImage, info.KernelVersion, info.ContainerRuntimeVersion}
		kinds[kind] = append(kinds[kind], node.Name)
	}
	return kinds, nil
}

// nodeCheckPod may run on any of nodes. Its image is never pulled, because only its sandbox has to start.
func nodeCheckPod(nodes []string, labels map[string]string) *corev1.Pod {
	terms := make([]corev1.NodeSelectorTerm, 0, len(nodes))
	for _, node := range nodes {
		terms = append(terms, corev1.NodeSelectorTerm{MatchFields: []corev1.NodeSelectorRequirement{{
			Key: metav1.ObjectNameField, Operator: corev1.NodeSelectorOpIn, Values: []string{node},
		}}})
	}
	resources := corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("16Mi"),
	}
	return &corev1.Pod{
		GenerateName: "loco-node-check-",
		Labels:       labels,
		Spec: corev1.PodSpec{
			HostUsers:                    new(false),
			AutomountServiceAccountToken: new(false),
			RestartPolicy:                corev1.RestartPolicyNever,
			Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
				RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: terms},
			}},
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot:   new(true),
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Containers: []corev1.Container{{
				Name:            "check",
				Image:           "loco-node-check:none",
				ImagePullPolicy: corev1.PullNever,
				Resources:       corev1.ResourceRequirements{Requests: resources, Limits: resources},
				SecurityContext: &corev1.SecurityContext{
					AllowPrivilegeEscalation: new(false),
					Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				},
			}},
		},
	}
}

// awaitSandbox waits until a test Pod's sandbox runs, and otherwise says why it does not.
func (c *Cluster) awaitSandbox(ctx context.Context, name string) error {
	pod, refusal := &corev1.Pod{}, ""
	// Requests use ctx, because one that starts at the poll's deadline fails without a Pod to report.
	err := wait.PollUntilContextTimeout(
		ctx,
		nodeCheckInterval,
		c.nodeCheckTimeout,
		true,
		func(context.Context) (bool, error) {
			current, err := c.client.CoreV1().Pods(metav1.NamespaceDefault).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			pod = current
			if podCondition(pod, corev1.PodReadyToStartContainers).Status == corev1.ConditionTrue {
				return true, nil
			}
			events, err := c.client.CoreV1().Events(metav1.NamespaceDefault).List(ctx, metav1.ListOptions{
				FieldSelector: "reason=FailedCreatePodSandBox,involvedObject.name=" + name,
			})
			if err != nil {
				return false, err
			}
			for _, event := range events.Items {
				refusal = event.Message
			}
			return false, nil
		},
	)
	if err == nil {
		return nil
	}
	if !wait.Interrupted(err) {
		return fmt.Errorf("read the test Pod %s: %w", name, err)
	}
	if pod.Spec.NodeName == "" {
		return fmt.Errorf(
			"no node took the test Pod %s: %s",
			name,
			cmp.Or(podCondition(pod, corev1.PodScheduled).Message, "it was not scheduled in time"),
		)
	}
	if strings.Contains(refusal, "unshare") || strings.Contains(refusal, "user namespace") {
		return fmt.Errorf(
			"node %s cannot start a Pod in its own user namespace, as every app on Loco runs; %s. The kubelet reported: %s",
			pod.Spec.NodeName,
			userNamespacesHelp,
			refusal,
		)
	}
	return fmt.Errorf(
		"node %s did not start the test Pod %s in time: %s",
		pod.Spec.NodeName,
		name,
		cmp.Or(refusal, pod.Status.Message, "the kubelet reported no reason"),
	)
}

func podCondition(pod *corev1.Pod, kind corev1.PodConditionType) corev1.PodCondition {
	for _, condition := range pod.Status.Conditions {
		if condition.Type == kind {
			return condition
		}
	}
	return corev1.PodCondition{}
}

package install

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	helmcommon "helm.sh/helm/v4/pkg/release/common"
	helmrelease "helm.sh/helm/v4/pkg/release/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/team-loco/loco/internal/platformrelease"
)

const (
	apiKey    = "api"
	bystander = "bystander"
)

func TestInstallationNeedsALocoadmInstall(t *testing.T) {
	cluster := connect(t)
	_, err := cluster.Installation(t.Context())
	require.ErrorContains(t, err, "run locoadm install")

	require.NoError(t, helm(t, cluster).Releases.Create(&helmrelease.Release{
		Name: ControlPlane, Namespace: platformrelease.Namespace, Version: 1,
		Info: &helmrelease.Info{Status: helmcommon.StatusDeployed},
	}))
	_, err = cluster.Installation(t.Context())
	require.ErrorContains(t, err, "was not installed by locoadm")
}

func TestInstallationStopsOnAClusterFluxManages(t *testing.T) {
	cluster := connect(t)
	require.NoError(t, cluster.applyCRDs(t.Context(), crd("helmreleases", helmReleaseResource.Group, "v2")))
	releases := cluster.dynamic.Resource(helmReleaseResource).Namespace(foreignSpace)
	_, err := releases.Create(t.Context(), object(t, `
apiVersion: helm.toolkit.fluxcd.io/v2
kind: Helmreleases
metadata: {name: platform, namespace: foreign}
spec: {releaseName: loco-control-plane}
`), metav1.CreateOptions{})
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, releases.Delete(context.Background(), "platform", metav1.DeleteOptions{}))
	})
	_, err = cluster.Installation(t.Context())
	require.ErrorContains(t, err, "flux HelmRelease foreign/platform manages Loco")
}

func TestUpgradeReusesTheOperatorsSettingsWithTheNewReleasesPins(t *testing.T) {
	cluster := connect(t)
	first := publish(t, firstVersion, nil)
	directory := controlPlane()
	directory.Values[ControlPlane][apiKey] = map[string]any{replicaCount: 3}
	directory.Values[platformrelease.CertManager] = map[string]any{replicaCount: 2}
	install(t, cluster, directory, first)

	installed, err := cluster.Installation(t.Context())
	require.NoError(t, err)
	require.Equal(t, map[string]string{ControlPlane: firstVersion}, installed.Versions)
	require.InDelta(t, 2, installed.Values[platformrelease.CertManager][replicaCount], 0)
	next := publish(t, nextVersion, nil)
	next.Commit = strings.Repeat("c", 40)
	reused := Directory{Values: installed.Values}
	require.NoError(t, cluster.Check(t.Context(), reused, next))
	require.NoError(t, cluster.Apply(t.Context(), controlPlaneStep(t), reused.Values[ControlPlane], next))

	require.Contains(t, rendered(t, cluster), "sha-"+next.Commit)
	require.NotContains(t, rendered(t, cluster), first.Commit)
	require.Contains(t, rendered(t, cluster), "replicas=3")
	installed, err = cluster.Installation(t.Context())
	require.NoError(t, err)
	require.Equal(t, map[string]string{ControlPlane: nextVersion}, installed.Versions)
}

// chartValues returns the control-plane values locoadm init writes, with the settings it leaves unset.
func chartValues(t *testing.T) map[string]any {
	t.Helper()
	return loader.MergeMaps(initialize(t).Values[ControlPlane], map[string]any{
		"certManager": map[string]any{"issuer": map[string]any{"type": "selfSigned"}},
	})
}

// apiDeployment renders the API's Deployment from this checkout's control-plane chart.
func apiDeployment(t *testing.T, cluster *Cluster, values map[string]any, release Release) *appsv1.Deployment {
	t.Helper()
	manifest, err := cluster.render(t.Context(), controlPlaneStep(t), values, release, action.DryRunClient)
	require.NoError(t, err)
	objects, err := decodeObjects([]byte(manifest))
	require.NoError(t, err)
	for _, object := range objects {
		if object.GetKind() == "Deployment" && object.GetName() == ControlPlane+"-api" {
			var deployment appsv1.Deployment
			require.NoError(t, fromUnstructured(object.Object, &deployment))
			return &deployment
		}
	}
	t.Fatal("the chart renders no API Deployment")
	return nil
}

func TestRealChartTakesPinsOnlyFromTheNewRelease(t *testing.T) {
	cluster, first := connect(t), locoRelease(t)
	next := first
	next.Commit = strings.Repeat("c", 40)
	// A Helm record holding the first release's pins beside the operator's settings.
	record := loader.MergeMaps(chartValues(t), controlPlaneStep(t).Values(first))
	record = loader.MergeMaps(record, map[string]any{apiKey: map[string]any{replicaCount: 3}})

	deployment := apiDeployment(t, cluster, record, next)

	require.Equal(t, int32(3), *deployment.Spec.Replicas)
	require.Contains(t, deployment.Spec.Template.Spec.Containers[0].Image, "sha-"+next.Commit)
	require.Contains(t, secretsRead(deployment.Spec.Template.Spec), "loco-api-env")
}

func TestChangedDatabaseURLRestartsTheAPIOnce(t *testing.T) {
	cluster := connect(t)
	ctx := t.Context()
	const unchanged = "unchanged"
	objects := func(databaseURL string) []*unstructured.Unstructured {
		env := secret(t, platformrelease.Namespace, "loco-api-env", "")
		env.Object["stringData"] = map[string]any{"DATABASE_URL": databaseURL}
		return []*unstructured.Unstructured{env, secret(t, platformrelease.Namespace, unchanged, "same")}
	}
	apply := func(databaseURL string) {
		require.NoError(t, cluster.ApplyObjects(ctx, Directory{Objects: objects(databaseURL)}))
	}
	apply("postgres://old")
	// Kubernetes keeps creation times in whole seconds.
	time.Sleep(time.Second)
	api := start(t, cluster, apiDeployment(t, cluster, chartValues(t), locoRelease(t)))
	other := api.DeepCopy()
	other.ObjectMeta = metav1.ObjectMeta{Name: bystander, Namespace: api.Namespace}
	labels := map[string]string{"app": bystander}
	other.Spec.Selector, other.Spec.Template.Labels = &metav1.LabelSelector{MatchLabels: labels}, labels
	other.Spec.Template.Spec.Containers[0].EnvFrom = []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{
		Name: unchanged,
	}}}
	other = start(t, cluster, other)

	restarted, err := cluster.RestartReaders(ctx, objects("postgres://old"))
	require.NoError(t, err)
	require.Empty(t, restarted)

	// A run killed here has changed the Secret and restarted nothing; the next one sees no difference.
	apply("postgres://new")
	changed, err := cluster.ChangedSecrets(ctx, Directory{Objects: objects("postgres://new")})
	require.NoError(t, err)
	require.Empty(t, changed)

	result := make(chan error, 1)
	go func() {
		var restartErr error
		restarted, restartErr = cluster.RestartReaders(ctx, objects("postgres://new"))
		result <- restartErr
	}()
	deployments := cluster.client.AppsV1().Deployments(platformrelease.Namespace)
	require.Eventually(t, func() bool {
		current, getErr := deployments.Get(ctx, api.Name, metav1.GetOptions{})
		return getErr == nil && current.Spec.Template.Annotations[restartedAt] != ""
	}, time.Minute, 100*time.Millisecond)
	select {
	case err = <-result:
		t.Fatalf("returned before the new Pods were ready: %v", err)
	case <-time.After(2 * rolloutInterval):
	}
	ready(t, cluster, api.Name)
	require.NoError(t, <-result)
	require.Equal(t, []string{platformrelease.Namespace + "/" + api.Name}, restarted)
	untouched, err := deployments.Get(ctx, other.Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.NotContains(t, untouched.Spec.Template.Annotations, restartedAt)

	pods := cluster.client.CoreV1().Pods(platformrelease.Namespace)
	var now int64
	require.NoError(t, pods.Delete(ctx, api.Name, metav1.DeleteOptions{GracePeriodSeconds: &now}))
	startPod(t, cluster, api)
	restarted, err = cluster.RestartReaders(ctx, objects("postgres://new"))
	require.NoError(t, err)
	require.Empty(t, restarted)
}

func TestPodCreatedInTheSecondOfTheWriteIsStale(t *testing.T) {
	cluster := connect(t)
	reader := start(t, cluster, apiDeployment(t, cluster, chartValues(t), locoRelease(t)))
	pod, err := cluster.client.CoreV1().Pods(reader.Namespace).Get(t.Context(), reader.Name, metav1.GetOptions{})
	require.NoError(t, err)
	written := pod.CreationTimestamp.Time
	item := workload{ObjectMeta: reader.ObjectMeta}
	item.Spec.Selector = reader.Spec.Selector
	for limit, want := range map[time.Time]bool{
		written.Add(-time.Second): false, written: true, written.Add(time.Second): true,
	} {
		stale, staleErr := cluster.podsUpTo(t.Context(), item, limit)
		require.NoError(t, staleErr)
		require.Equal(t, want, stale, limit.Sub(written))
	}
}

func TestClickHousePasswordsCannotChange(t *testing.T) {
	cluster := connect(t)
	ctx := t.Context()
	changed := []string{"loco-system/loco-api-env", "loco-system/renamed", "loco-system/loco-clickhouse-operator"}
	require.NoError(t, cluster.CheckReplaceable(ctx, changed))

	createClickHouse(t, cluster, "renamed")
	err := cluster.CheckReplaceable(ctx, changed)
	require.ErrorContains(
		t,
		err,
		"cannot change loco-system/renamed, loco-system/loco-clickhouse-operator: the passwords",
	)
	require.NoError(t, cluster.CheckReplaceable(ctx, changed[:1]))
}

// start creates the Deployment and one Pod of it, which envtest has no controller to create.
func start(t *testing.T, cluster *Cluster, deployment *appsv1.Deployment) *appsv1.Deployment {
	t.Helper()
	created, err := cluster.client.AppsV1().Deployments(platformrelease.Namespace).
		Create(t.Context(), deployment, metav1.CreateOptions{})
	require.NoError(t, err)
	startPod(t, cluster, created)
	t.Cleanup(func() {
		var now int64
		require.NoError(t, cluster.client.CoreV1().Pods(created.Namespace).
			Delete(context.Background(), created.Name, metav1.DeleteOptions{GracePeriodSeconds: &now}))
	})
	return created
}

func startPod(t *testing.T, cluster *Cluster, deployment *appsv1.Deployment) {
	t.Helper()
	pod := &corev1.Pod{
		ObjectMeta: *deployment.Spec.Template.ObjectMeta.DeepCopy(), Spec: deployment.Spec.Template.Spec,
	}
	pod.Name = deployment.Name
	pod.Spec.ServiceAccountName = ""
	_, err := cluster.client.CoreV1().Pods(deployment.Namespace).Create(t.Context(), pod, metav1.CreateOptions{})
	require.NoError(t, err)
}

// ready reports the Deployment's rollout as finished.
func ready(t *testing.T, cluster *Cluster, name string) {
	t.Helper()
	deployments := cluster.client.AppsV1().Deployments(platformrelease.Namespace)
	current, err := deployments.Get(t.Context(), name, metav1.GetOptions{})
	require.NoError(t, err)
	replicas := *current.Spec.Replicas
	current.Status = appsv1.DeploymentStatus{
		ObservedGeneration: current.Generation,
		Replicas:           replicas, UpdatedReplicas: replicas, ReadyReplicas: replicas, AvailableReplicas: replicas,
		Conditions: []appsv1.DeploymentCondition{
			{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue},
			{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable"},
		},
	}
	_, err = deployments.UpdateStatus(t.Context(), current, metav1.UpdateOptions{})
	require.NoError(t, err)
}

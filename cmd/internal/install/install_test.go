package install

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ociname "github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/stretchr/testify/require"
	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/kube"
	helmcommon "helm.sh/helm/v4/pkg/release/common"
	helmrelease "helm.sh/helm/v4/pkg/release/v1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	"github.com/team-loco/loco/internal/platformrelease"
)

const (
	testContext  = "envtest"
	firstVersion = "1.0.0"
	nextVersion  = "1.1.0"
	foreignSpace = "foreign"

	certManagerVersion = "v1.22.0"
	replicaCount       = "replicaCount"
)

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

// run starts one API server for the package's tests, which reset it between them.
func run(m *testing.M) int {
	environment := &envtest.Environment{DownloadBinaryAssets: os.Getenv("KUBEBUILDER_ASSETS") == ""}
	if _, err := environment.Start(); err != nil {
		log.Print(err)
		return 1
	}
	defer func() {
		if err := environment.Stop(); err != nil {
			log.Print(err)
		}
	}()
	directory, err := os.MkdirTemp("", "locoadm-install-")
	if err != nil {
		log.Print(err)
		return 1
	}
	defer os.RemoveAll(directory)
	kubeconfig := filepath.Join(directory, "kubeconfig")
	if err = os.WriteFile(kubeconfig, environment.KubeConfig, 0600); err != nil {
		log.Print(err)
		return 1
	}
	if err = os.Setenv("KUBECONFIG", kubeconfig); err != nil {
		log.Print(err)
		return 1
	}
	return m.Run()
}

func TestInstallFinishesOnceAndRecordsOnlyOperatorValues(t *testing.T) {
	cluster := connect(t)
	release := publish(t, firstVersion, nil)
	directory := controlPlane()
	directory.Values[ControlPlane]["postgres"] = map[string]any{"enabled": true}
	directory.Values[ControlPlane]["api"] = map[string]any{
		"image": map[string]any{"tag": "stale"}, replicaCount: 3,
	}
	solver := secret(t, platformrelease.CertManager, "dns-token", "token")
	directory.Objects = []*unstructured.Unstructured{
		secret(t, "loco-telemetry", "ingest-token", "token"), solver, namespace(t, "loco-telemetry"),
	}

	install(t, cluster, directory, release)

	system, err := cluster.client.CoreV1().Namespaces().Get(t.Context(), "loco-system", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "restricted", system.Labels["pod-security.kubernetes.io/enforce"])
	_, err = cluster.client.CoreV1().Secrets(solver.GetNamespace()).
		Get(t.Context(), solver.GetName(), metav1.GetOptions{})
	require.NoError(t, err)
	crd, err := cluster.dynamic.Resource(crdResource).
		Get(t.Context(), "loco-builds-crds.test.loco", metav1.GetOptions{})
	require.NoError(t, err)
	served, err := established(crd)
	require.NoError(t, err)
	require.True(t, served)
	require.Contains(t, rendered(t, cluster), "sha-"+release.Commit)
	require.Contains(t, rendered(t, cluster), "replicas=3")

	version, values, found, err := cluster.Installed(ControlPlane)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, firstVersion, version)
	require.Equal(
		t,
		map[string]any{
			"postgres": map[string]any{"enabled": true},
			"api":      map[string]any{"image": map[string]any{}, replicaCount: 3.0},
		},
		values,
	)

	install(t, cluster, directory, release)
	for _, candidate := range Steps() {
		if candidate.Enabled(directory) {
			configuration, helmErr := cluster.helm(candidate.Namespace)
			require.NoError(t, helmErr)
			record, _, recordErr := lastRevision(configuration, candidate.Release)
			require.NoError(t, recordErr)
			require.Equal(t, 1, record.Version, candidate.Release)
		}
	}

	directory.Values[ControlPlane]["api"] = map[string]any{replicaCount: 4}
	install(t, cluster, directory, release)
	require.Contains(t, rendered(t, cluster), "replicas=4")
}

func TestFailedUpgradeRestoresThePreviousRevision(t *testing.T) {
	cluster := connect(t)
	first := publish(t, firstVersion, nil)
	install(t, cluster, controlPlane(), first)
	// The API server rejects the Service after Helm has recorded the upgrade.
	next := publish(t, nextVersion, map[string]string{"broken.yaml": `
apiVersion: v1
kind: Service
metadata: {name: broken}
spec: {clusterIP: 1.2.3.4, ports: [{port: 80}]}
`})
	next.Commit = strings.Repeat("c", 40)

	pods := cluster.client.CoreV1().Pods(platformrelease.Namespace)
	pod := &corev1.Pod{}
	require.NoError(t, yaml.UnmarshalStrict([]byte(`
metadata: {name: ui, labels: {app: loco-control-plane-ui}}
spec:
  securityContext: {runAsNonRoot: true, seccompProfile: {type: RuntimeDefault}}
  containers:
    - {name: ui, image: ui, securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}}
`), pod))
	pod, err := pods.Create(t.Context(), pod, metav1.CreateOptions{})
	require.NoError(t, err)
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name:  "ui",
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
	}}
	_, err = pods.UpdateStatus(t.Context(), pod, metav1.UpdateOptions{})
	require.NoError(t, err)

	err = cluster.Apply(t.Context(), controlPlaneStep(t), controlPlane().Values[ControlPlane], next)

	require.ErrorContains(t, err, "clusterIP")
	require.ErrorContains(t, err, "pod ui container ui: ImagePullBackOff")
	require.ErrorContains(t, err, "back on its previous revision")
	require.Contains(t, rendered(t, cluster), "sha-"+first.Commit)
	require.Equal(t, helmcommon.StatusDeployed, revision(t, cluster).Info.Status)
	version, _, _, err := cluster.Installed(ControlPlane)
	require.NoError(t, err)
	require.Equal(t, firstVersion, version)
}

func TestHelmRollbackRestoresTheEarlierPinsAndVersion(t *testing.T) {
	cluster := connect(t)
	first, next := publish(t, firstVersion, nil), publish(t, nextVersion, nil)
	next.Commit = strings.Repeat("c", 40)
	install(t, cluster, controlPlane(), first)
	upgrade := func() {
		require.NoError(t, cluster.Apply(t.Context(), controlPlaneStep(t), nil, next))
		require.Contains(t, rendered(t, cluster), "sha-"+next.Commit)
	}
	upgrade()

	// The helm command applies under its own name.
	manager := kube.ManagedFieldsManager
	kube.ManagedFieldsManager = "helm"
	undo := action.NewRollback(helm(t, cluster))
	undo.WaitStrategy = kube.HookOnlyStrategy
	err := undo.Run(ControlPlane)
	kube.ManagedFieldsManager = manager
	require.NoError(t, err)

	require.Contains(t, rendered(t, cluster), "sha-"+first.Commit)
	version, _, _, err := cluster.Installed(ControlPlane)
	require.NoError(t, err)
	require.Equal(t, firstVersion, version)
	upgrade()
}

func TestInterruptedInstallFinishesOnTheNextRun(t *testing.T) {
	cluster := connect(t)
	release := publish(t, firstVersion, map[string]string{"setup.yaml": `
apiVersion: batch/v1
kind: Job
metadata: {name: setup}
spec:
  template:
    spec:
      restartPolicy: Never
      containers: [{name: setup, image: setup}]
`})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	step, result := controlPlaneStep(t), make(chan error, 1)
	go func() {
		result <- cluster.Apply(ctx, step, nil, release)
	}()
	jobs := cluster.client.BatchV1().Jobs(platformrelease.Namespace)
	var job *batchv1.Job
	require.Eventually(t, func() bool {
		var err error
		job, err = jobs.Get(t.Context(), "setup", metav1.GetOptions{})
		return err == nil
	}, time.Minute, 100*time.Millisecond)
	select {
	case err := <-result:
		t.Fatalf("install returned while its Job was running: %v", err)
	case <-time.After(3 * time.Second):
	}
	cancel()
	require.ErrorIs(t, <-result, context.Canceled)
	require.Equal(t, helmcommon.StatusFailed, revision(t, cluster).Info.Status)

	now := metav1.Now()
	job.Status = batchv1.JobStatus{
		Succeeded: 1, StartTime: &now, CompletionTime: &now,
		Conditions: []batchv1.JobCondition{
			{Type: batchv1.JobSuccessCriteriaMet, Status: corev1.ConditionTrue},
			{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
		},
	}
	_, err := jobs.UpdateStatus(t.Context(), job, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.NoError(t, cluster.Apply(t.Context(), controlPlaneStep(t), nil, release))
	require.Equal(t, helmcommon.StatusDeployed, revision(t, cluster).Info.Status)
}

func TestKilledInstallIsTakenOverOnceItCannotBeRunning(t *testing.T) {
	cluster := connect(t)
	release := publish(t, firstVersion, nil)
	install(t, cluster, controlPlane(), release)
	record := revision(t, cluster)
	setPending := func(started time.Time) {
		record.Info.Status, record.Info.LastDeployed = helmcommon.StatusPendingInstall, started
		require.NoError(t, helm(t, cluster).Releases.Update(record))
	}

	started := time.Now()
	setPending(started)
	for _, err := range []error{
		cluster.Check(t.Context(), controlPlane(), release),
		cluster.Apply(t.Context(), controlPlaneStep(t), nil, release),
	} {
		require.ErrorContains(t, err, started.Format(time.TimeOnly))
		require.ErrorContains(t, err, started.Add(chartTimeout).Format(time.TimeOnly))
	}
	require.Equal(t, helmcommon.StatusPendingInstall, revision(t, cluster).Info.Status)

	setPending(started.Add(-chartTimeout))
	install(t, cluster, controlPlane(), release)
	require.Equal(t, helmcommon.StatusDeployed, revision(t, cluster).Info.Status)
}

func TestCheckVersionRefusesAnotherRelease(t *testing.T) {
	cluster := connect(t)
	first, next := publish(t, firstVersion, nil), publish(t, nextVersion, nil)
	install(t, cluster, controlPlane(), first)
	require.ErrorContains(
		t, cluster.CheckVersion(next), "loco-control-plane is installed at Loco 1.0.0, not 1.1.0; run locoadm upgrade",
	)

	// Without a revision that worked, 1.0.0 is not running.
	record := revision(t, cluster)
	record.SetStatus(helmcommon.StatusFailed, "failed")
	require.NoError(t, helm(t, cluster).Releases.Update(record))
	install(t, cluster, controlPlane(), next)
	require.ErrorContains(t, cluster.CheckVersion(first), "cannot install Loco 1.0.0 over")
}

func TestApplyLeavesAPrerequisiteTheClusterRunsAlone(t *testing.T) {
	cluster := connect(t)
	deploy(t, cluster, platformrelease.CertManager, certManagerVersion, 1)
	install(t, cluster, controlPlane(), publish(t, firstVersion, nil))
	_, _, found, err := cluster.Installed(platformrelease.CertManager)
	require.NoError(t, err)
	require.False(t, found)
}

func TestCheckRefusesAClusterItCannotUse(t *testing.T) {
	const gatewayConfig = `
gateway: {controllerName: gateway.envoyproxy.io/gatewayclass-controller}
extensionApis: {enableBackend: true}
provider: {type: Kubernetes, kubernetes: {deploy: {type: %s}}}
`
	gateway := func(t *testing.T, cluster *Cluster, version, mode string) {
		t.Helper()
		_, err := cluster.client.CoreV1().ConfigMaps(foreignSpace).Create(t.Context(), &corev1.ConfigMap{
			Name: "envoy-gateway-config",
			Data: map[string]string{"envoy-gateway.yaml": fmt.Sprintf(gatewayConfig, mode)},
		}, metav1.CreateOptions{})
		require.NoError(t, err)
		deploy(t, cluster, "gateway-helm", version, 1)
	}
	for _, test := range []struct {
		name    string
		prepare func(*testing.T, *Cluster)
		// want is the error; empty means Check passes.
		want string
	}{
		{"cert-manager one minor behind", func(t *testing.T, c *Cluster) {
			t.Helper()
			deploy(t, c, platformrelease.CertManager, "v1.21.3", 1)
		}, ""},
		{"old cert-manager", func(t *testing.T, c *Cluster) {
			t.Helper()
			deploy(t, c, platformrelease.CertManager, "v1.20.9", 1)
		}, "cert-manager v1.20.9 in namespace foreign was not installed by locoadm and Loco cannot use it: " +
			"it is older than v1.21.0"},
		{"stopped cert-manager", func(t *testing.T, c *Cluster) {
			t.Helper()
			deploy(t, c, platformrelease.CertManager, certManagerVersion, 0)
		}, "no available replicas"},
		{"matching Envoy Gateway", func(t *testing.T, c *Cluster) {
			t.Helper()
			gateway(t, c, "v1.10.1", "GatewayNamespace")
		}, ""},
		{"Envoy Gateway in another mode", func(t *testing.T, c *Cluster) {
			t.Helper()
			gateway(t, c, "v1.10.1", "ControllerNamespace")
		}, "its provider.kubernetes.deploy.type is not GatewayNamespace"},
		{"Envoy Gateway at another version", func(t *testing.T, c *Cluster) {
			t.Helper()
			gateway(t, c, "v1.9.0", "GatewayNamespace")
		}, "its version is not v1.10.1"},
		{"control plane another tool installed", func(t *testing.T, c *Cluster) {
			t.Helper()
			require.NoError(t, helm(t, c).Releases.Create(&helmrelease.Release{
				Name: ControlPlane, Namespace: platformrelease.Namespace, Version: 1,
				Info: &helmrelease.Info{Status: helmcommon.StatusDeployed},
			}))
		}, "locoadm did not install Helm release loco-control-plane in namespace loco-system"},
		{"cert-manager release without its Deployment", func(t *testing.T, c *Cluster) {
			t.Helper()
			configuration, err := c.helm(platformrelease.CertManager)
			require.NoError(t, err)
			require.NoError(t, configuration.Releases.Create(&helmrelease.Release{
				Name: platformrelease.CertManager, Namespace: platformrelease.CertManager, Version: 1,
				Info: &helmrelease.Info{Status: helmcommon.StatusDeployed},
			}))
		}, "locoadm did not install Helm release cert-manager in namespace cert-manager"},
		{"Flux", func(t *testing.T, c *Cluster) {
			t.Helper()
			require.NoError(t, c.applyCRDs(t.Context(), crd("helmreleases", helmReleaseResource.Group, "v2")))
			_, err := c.dynamic.Resource(helmReleaseResource).Namespace(foreignSpace).Create(
				t.Context(),
				object(t, `{apiVersion: helm.toolkit.fluxcd.io/v2, kind: Helmreleases, metadata: {name: platform}, `+
					`spec: {releaseName: loco-control-plane}}`),
				metav1.CreateOptions{},
			)
			require.NoError(t, err)
			t.Cleanup(func() {
				require.NoError(t, c.dynamic.Resource(helmReleaseResource).Namespace(foreignSpace).
					Delete(context.Background(), "platform", metav1.DeleteOptions{}))
			})
		}, "flux HelmRelease foreign/platform manages Loco"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cluster := connect(t)
			test.prepare(t, cluster)
			err := cluster.Check(t.Context(), controlPlane(), publish(t, firstVersion, nil))
			if test.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, test.want)
		})
	}
}

func TestChangedSecretsAreNamedAndUpdated(t *testing.T) {
	cluster := connect(t)
	objects := func(value string) []*unstructured.Unstructured {
		return []*unstructured.Unstructured{
			secret(t, platformrelease.Namespace, "loco-api-env", value),
			secret(t, platformrelease.Namespace, "same", "same"),
		}
	}
	require.NoError(t, cluster.ApplyObjects(t.Context(), Directory{Objects: objects("original")}))

	changed, err := cluster.ChangedSecrets(t.Context(), Directory{Objects: append(
		objects("replacement"), secret(t, platformrelease.Namespace, "missing", "new"),
	)})
	require.NoError(t, err)
	require.Equal(t, []string{"loco-system/loco-api-env"}, changed)

	require.NoError(t, cluster.ApplyObjects(t.Context(), Directory{Objects: objects("replacement")}))
	require.Equal(t, "replacement", secretValue(t, cluster, "loco-api-env"))
}

func TestOperatorNamespaceLabelsSurviveARunWithoutTheirFiles(t *testing.T) {
	cluster := connect(t)
	directory := controlPlane()
	for _, name := range []string{platformrelease.Namespace, platformrelease.CertManager} {
		labeled := namespace(t, name)
		labeled.SetLabels(map[string]string{"team": "platform"})
		directory.Objects = append(directory.Objects, labeled)
	}
	require.NoError(t, cluster.ApplyObjects(t.Context(), directory))
	require.NoError(t, cluster.ApplyObjects(t.Context(), controlPlane()))
	for _, name := range []string{platformrelease.Namespace, platformrelease.CertManager} {
		current, err := cluster.client.CoreV1().Namespaces().Get(t.Context(), name, metav1.GetOptions{})
		require.NoError(t, err)
		require.Equal(t, "platform", current.Labels["team"], name)
	}
}

func TestSealKeyIsNeverReplaced(t *testing.T) {
	cluster := connect(t)
	require.NoError(t, cluster.ApplyObjects(t.Context(), Directory{Objects: []*unstructured.Unstructured{
		secret(t, platformrelease.Namespace, sealSecret, "original"),
	}}))
	replacement := []*unstructured.Unstructured{secret(t, platformrelease.Namespace, sealSecret, "replacement")}

	_, changedErr := cluster.ChangedSecrets(t.Context(), Directory{Objects: replacement})
	for _, err := range []error{changedErr, cluster.ApplyObjects(t.Context(), Directory{Objects: replacement})} {
		require.ErrorContains(t, err, "holds another seal key")
		require.NotContains(t, err.Error(), "original")
		require.NotContains(t, err.Error(), "replacement")
	}
	require.Equal(t, "original", secretValue(t, cluster, sealSecret))
}

func secretValue(t *testing.T, cluster *Cluster, name string) string {
	t.Helper()
	current, err := cluster.client.CoreV1().Secrets(platformrelease.Namespace).
		Get(t.Context(), name, metav1.GetOptions{})
	require.NoError(t, err)
	return string(current.Data["key"])
}

// connect returns the test cluster without anything an earlier test left on it.
func connect(t *testing.T) *Cluster {
	t.Helper()
	cluster, err := Connect(testContext)
	require.NoError(t, err)
	ctx := t.Context()
	for _, name := range []string{platformrelease.Namespace, platformrelease.CertManager, "cnpg-system", foreignSpace} {
		_, err = cluster.client.CoreV1().Namespaces().
			Create(ctx, &corev1.Namespace{Name: name}, metav1.CreateOptions{})
		if !apierrors.IsAlreadyExists(err) {
			require.NoError(t, err)
		}
		all, now := metav1.ListOptions{}, metav1.DeleteOptions{}
		require.NoError(t, cluster.client.CoreV1().Secrets(name).DeleteCollection(ctx, now, all))
		require.NoError(t, cluster.client.CoreV1().ConfigMaps(name).DeleteCollection(ctx, now, all))
		require.NoError(t, cluster.client.AppsV1().Deployments(name).DeleteCollection(ctx, now, all))
	}
	return cluster
}

func helm(t *testing.T, cluster *Cluster) *action.Configuration {
	t.Helper()
	configuration, err := cluster.helm(platformrelease.Namespace)
	require.NoError(t, err)
	return configuration
}

func revision(t *testing.T, cluster *Cluster) *helmrelease.Release {
	t.Helper()
	record, found, err := lastRevision(helm(t, cluster), ControlPlane)
	require.NoError(t, err)
	require.True(t, found)
	return record
}

func controlPlaneStep(t *testing.T) Step {
	t.Helper()
	chart, ok := platformrelease.Lookup(ControlPlane)
	require.True(t, ok)
	return Step{chart}
}

// install runs what the install command runs for a control plane.
func install(t *testing.T, cluster *Cluster, directory Directory, release Release) {
	t.Helper()
	require.NoError(t, cluster.CheckVersion(release))
	require.NoError(t, cluster.Check(t.Context(), directory, release))
	require.NoError(t, cluster.ApplyObjects(t.Context(), directory))
	require.NoError(t, cluster.ApplyCRDs(t.Context(), release))
	for _, candidate := range Steps() {
		if candidate.Enabled(directory) {
			require.NoError(t, cluster.Apply(t.Context(), candidate, directory.Values[candidate.Release], release))
		}
	}
}

func controlPlane() Directory {
	return Directory{Name: "control-plane", Values: map[string]map[string]any{ControlPlane: {}}}
}

func rendered(t *testing.T, cluster *Cluster) string {
	t.Helper()
	config, err := cluster.client.CoreV1().ConfigMaps(platformrelease.Namespace).
		Get(t.Context(), ControlPlane, metav1.GetOptions{})
	require.NoError(t, err)
	return config.Data["values"]
}

func deploy(t *testing.T, cluster *Cluster, chart, version string, available int32) {
	t.Helper()
	labels := map[string]string{"app.kubernetes.io/name": chart, "app.kubernetes.io/version": version}
	deployments := cluster.client.AppsV1().Deployments(foreignSpace)
	deployment, err := deployments.Create(t.Context(), &appsv1.Deployment{
		Name: chart, Labels: labels,
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: chart, Image: chart}}},
			},
		},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
	deployment.Status = appsv1.DeploymentStatus{Replicas: 1, ReadyReplicas: available, AvailableReplicas: available}
	_, err = deployments.UpdateStatus(t.Context(), deployment, metav1.UpdateOptions{})
	require.NoError(t, err)
}

func namespace(t *testing.T, name string) *unstructured.Unstructured {
	t.Helper()
	return object(t, fmt.Sprintf("{apiVersion: v1, kind: Namespace, metadata: {name: %s}}", name))
}

func secret(t *testing.T, namespace, name, value string) *unstructured.Unstructured {
	t.Helper()
	return object(t, fmt.Sprintf(
		"{apiVersion: v1, kind: Secret, metadata: {name: %s, namespace: %s}, stringData: {key: %s}}",
		name, namespace, value,
	))
}

func object(t *testing.T, manifest string) *unstructured.Unstructured {
	t.Helper()
	objects, err := decodeObjects([]byte(manifest))
	require.NoError(t, err)
	require.Len(t, objects, 1)
	return objects[0]
}

func crd(plural, group, version string) []byte {
	return fmt.Appendf(nil, `
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: %[1]s.%[2]s}
spec:
  group: %[2]s
  scope: Namespaced
  names: {plural: %[1]s, kind: %[4]s}
  versions:
    - name: %[3]s
      served: true
      storage: true
      schema: {openAPIV3Schema: {type: object, x-kubernetes-preserve-unknown-fields: true}}
`, plural, group, version, strings.ToUpper(plural[:1])+plural[1:])
}

// publish pushes a release of small charts to a registry. The control-plane chart also holds templates.
func publish(t *testing.T, version string, templates map[string]string) Release {
	t.Helper()
	release := Release{
		Version: version, Commit: strings.Repeat("b", 40),
		Artifacts: map[string]string{}, Images: map[string]string{},
	}
	for _, image := range platformrelease.Images {
		release.Images[image] = "registry.test/" + image + "@sha256:" + strings.Repeat("a", 64)
	}
	server := registryServer(t)
	for _, artifact := range platformrelease.CRDs {
		release.Artifacts[artifact] = push(t, server, artifact, archive(t, map[string]string{
			"crd.yaml":           string(crd(artifact+"s", "test.loco", "v1")),
			"kustomization.yaml": "kind: Kustomization",
		}))
	}
	appVersions := map[string]string{
		platformrelease.CertManager: certManagerVersion, platformrelease.EnvoyGateway: "v1.10.1",
	}
	for _, chart := range platformrelease.Charts {
		name := chart.Release
		files := map[string]string{"values.yaml": "{}", "templates/NOTES.txt": ""}
		switch chart.Release {
		case platformrelease.EnvoyGateway:
			name = "gateway-helm"
			files["values.yaml"] = "config: {envoyGateway: {gateway: " +
				"{controllerName: gateway.envoyproxy.io/gatewayclass-controller}}}"
		case ControlPlane:
			files["values.yaml"] = "api: {replicaCount: 2}"
			files["templates/values.yaml"] = `
apiVersion: v1
kind: ConfigMap
metadata: {name: loco-control-plane}
data: {values: "{{ .Values.api.image.tag }} replicas={{ .Values.api.replicaCount }}"}
`
			for file, content := range templates {
				files["templates/"+file] = content
			}
		}
		files["Chart.yaml"] = fmt.Sprintf(
			"apiVersion: v2\nname: %s\nversion: 1.0.0\nappVersion: %q\n", name, appVersions[chart.Release],
		)
		packaged := map[string]string{}
		for file, content := range files {
			packaged[name+"/"+file] = content
		}
		release.Artifacts[chart.Artifact] = push(t, server, chart.Artifact, archive(t, packaged))
	}
	return release
}

func registryServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)
	return server
}

func push(t *testing.T, server *httptest.Server, artifact string, data []byte) string {
	t.Helper()
	image, err := mutate.AppendLayers(
		empty.Image,
		static.NewLayer(data, types.MediaType("application/vnd.oci.image.layer.v1.tar+gzip")),
	)
	require.NoError(t, err)
	repository, err := ociname.NewRepository(strings.TrimPrefix(server.URL, "http://") + "/" + artifact)
	require.NoError(t, err)
	digest, err := image.Digest()
	require.NoError(t, err)
	reference := repository.Digest(digest.String())
	require.NoError(t, remote.Write(reference, image))
	return reference.String()
}

func archive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var data bytes.Buffer
	compressed := gzip.NewWriter(&data)
	writer := tar.NewWriter(compressed)
	for file, content := range files {
		require.NoError(t, writer.WriteHeader(&tar.Header{Name: file, Mode: 0600, Size: int64(len(content))}))
		_, err := writer.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	require.NoError(t, compressed.Close())
	return data.Bytes()
}

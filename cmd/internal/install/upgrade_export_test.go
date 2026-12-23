package install

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/kube"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/team-loco/loco/internal/platformrelease"
)

// TestContext is the kubeconfig context of the package's API server.
const TestContext = testContext

// Installed is a test cluster with a control plane on it.
type Installed struct{ cluster *Cluster }

// Publish publishes a release whose control-plane chart also runs readers: one StatefulSet named after
// each Secret, which reads it if it exists.
func Publish(t *testing.T, version string, readers ...string) Release {
	t.Helper()
	templates := map[string]string{}
	for _, name := range readers {
		templates[name+".yaml"] = fmt.Sprintf(`
apiVersion: apps/v1
kind: StatefulSet
metadata: {name: %[1]s}
spec:
  replicas: 0
  selector: {matchLabels: {app: %[1]s}}
  template:
    metadata: {labels: {app: %[1]s}}
    spec:
      containers: [{name: app, image: app, envFrom: [{secretRef: {name: %[1]s, optional: true}}]}]
`, name)
	}
	return publish(t, version, templates)
}

// SecretManifest returns a Secret in loco-system with data, such as "key: value, other: value".
func SecretManifest(name, data string) string {
	return fmt.Sprintf(
		"{apiVersion: v1, kind: Secret, metadata: {name: %s, namespace: loco-system}, stringData: {%s}}",
		name, data)
}

// PublishBroken publishes a release whose control-plane chart the API server refuses.
func PublishBroken(t *testing.T, version string) Release {
	t.Helper()
	return publish(t, version, map[string]string{"service.yaml": brokenService})
}

// RunCertManager runs a cert-manager that locoadm did not install.
func RunCertManager(t *testing.T, cluster *Cluster) {
	t.Helper()
	deploy(t, cluster, platformrelease.CertManager, certManagerVersion, 1)
}

// NewInstalled installs the directory at path on a prepared cluster. With clickHouse, a ClickHouse installation reads
// that Secret.
func NewInstalled(
	t *testing.T, path string, release Release, clickHouse string, prepare ...func(*testing.T, *Cluster),
) Installed {
	t.Helper()
	cluster := connect(t)
	for _, step := range prepare {
		step(t, cluster)
	}
	runStatefulSets(t, cluster)
	directory, err := ReadDirectory(path)
	require.NoError(t, err)
	install(t, cluster, directory, release)
	if clickHouse != "" {
		createClickHouse(t, cluster, clickHouse)
	}
	return Installed{cluster}
}

// CheckInstall runs the checks locoadm install makes on what the cluster holds.
func (i Installed) CheckInstall(t *testing.T, path string, release Release) error {
	t.Helper()
	require.NoError(t, i.cluster.CheckVersion(release))
	directory, err := ReadDirectory(path)
	require.NoError(t, err)
	_, err = i.cluster.CheckSecrets(t.Context(), directory)
	return err
}

// Values returns what the control-plane chart rendered.
func (i Installed) Values(t *testing.T) string {
	t.Helper()
	return rendered(t, i.cluster)
}

// CertManager returns the Loco version that installed cert-manager and the operator's values for it.
func (i Installed) CertManager(t *testing.T) (string, map[string]any) {
	t.Helper()
	version, values, _, err := i.cluster.Installed(platformrelease.CertManager)
	require.NoError(t, err)
	return version, values
}

// runStatefulSets reports every StatefulSet as rolled out, which envtest has no controller to do.
func runStatefulSets(t *testing.T, cluster *Cluster) {
	t.Helper()
	sets := cluster.client.AppsV1().StatefulSets(platformrelease.Namespace)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		wait.UntilWithContext(ctx, func(ctx context.Context) {
			listed, err := sets.List(ctx, metav1.ListOptions{})
			if err != nil {
				return
			}
			for _, set := range listed.Items {
				if set.Status.ObservedGeneration == set.Generation {
					continue
				}
				set.Status.ObservedGeneration = set.Generation
				// A conflict is tried again on the next tick.
				if _, err = sets.UpdateStatus(ctx, &set, metav1.UpdateOptions{}); err != nil {
					return
				}
			}
		}, 50*time.Millisecond)
	}()
	t.Cleanup(func() {
		cancel()
		<-stopped
		require.NoError(t, sets.DeleteCollection(context.Background(), metav1.DeleteOptions{}, metav1.ListOptions{}))
	})
}

// Rollouts returns how often the Pods of each StatefulSet were rolled out, and the control plane's Helm revision.
func (i Installed) Rollouts(t *testing.T) (map[string]int64, int) {
	t.Helper()
	listed, err := i.cluster.client.AppsV1().StatefulSets(platformrelease.Namespace).
		List(t.Context(), metav1.ListOptions{})
	require.NoError(t, err)
	rollouts := map[string]int64{}
	for _, set := range listed.Items {
		rollouts[set.Name] = set.Generation
	}
	return rollouts, revision(t, i.cluster).Version
}

// ApplySecrets writes the Secrets in the directory at path, as an upgrade killed before its charts does.
func (i Installed) ApplySecrets(t *testing.T, path string) {
	t.Helper()
	directory, err := ReadDirectory(path)
	require.NoError(t, err)
	require.NoError(t, i.cluster.ApplyObjects(t.Context(), directory))
}

// Rollback runs what helm rollback runs for the control plane.
func (i Installed) Rollback(t *testing.T, version int) {
	t.Helper()
	undo := action.NewRollback(helm(t, i.cluster))
	undo.Version, undo.WaitStrategy, undo.Timeout = version, kube.LegacyStrategy, time.Minute
	require.NoError(t, undo.Run(ControlPlane))
}

// Versions returns the resource version of every object an upgrade can write.
func (i Installed) Versions(t *testing.T) map[string]string {
	t.Helper()
	versions := map[string]string{}
	for _, resource := range []schema.GroupVersionResource{
		corev1.SchemeGroupVersion.WithResource("namespaces"),
		corev1.SchemeGroupVersion.WithResource("secrets"),
		corev1.SchemeGroupVersion.WithResource("configmaps"),
		apiextensionsv1.SchemeGroupVersion.WithResource("customresourcedefinitions"),
	} {
		listed, err := i.cluster.dynamic.Resource(resource).List(t.Context(), metav1.ListOptions{})
		require.NoError(t, err)
		require.NotEmpty(t, listed.Items)
		for _, item := range listed.Items {
			versions[resource.Resource+"/"+item.GetNamespace()+"/"+item.GetName()] = item.GetResourceVersion()
		}
	}
	return versions
}

// createClickHouse creates a ClickHouse installation whose ingest user reads its password from the Secret.
func createClickHouse(t *testing.T, cluster *Cluster, secretName string) {
	t.Helper()
	definition := crd(clickHouseResource.Resource, clickHouseResource.Group, clickHouseResource.Version)
	require.NoError(t, cluster.applyCRDs(t.Context(), []*unstructured.Unstructured{object(t, string(definition))}))
	installations := cluster.dynamic.Resource(clickHouseResource).Namespace("loco-system")
	_, err := installations.Create(t.Context(), object(t, fmt.Sprintf(`
apiVersion: clickhouse.altinity.com/v1
kind: Clickhouseinstallations
metadata: {name: loco-clickhouse}
spec:
  configuration:
    users:
      loco_ingest/profile: loco_ingest
      loco_ingest/password: {valueFrom: {secretKeyRef: {name: %s, key: password}}}
`, secretName)), metav1.CreateOptions{})
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, installations.Delete(context.Background(), "loco-clickhouse", metav1.DeleteOptions{}))
	})
}

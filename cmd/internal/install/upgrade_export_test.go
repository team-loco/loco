package install

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// TestContext is the kubeconfig context of the package's API server.
const TestContext = testContext

// Installed is a test cluster with a control plane on it.
type Installed struct{ cluster *Cluster }

func Publish(t *testing.T, version string) Release {
	t.Helper()
	return publish(t, version, nil)
}

func SecretManifest(name, value string) string {
	return fmt.Sprintf(
		"{apiVersion: v1, kind: Secret, metadata: {name: %s, namespace: loco-system}, stringData: {key: %s}}",
		name, value)
}

// NewInstalled installs the directory at path. With clickHouse, a ClickHouse installation reads that Secret.
func NewInstalled(t *testing.T, path string, release Release, clickHouse string) Installed {
	t.Helper()
	cluster := connect(t)
	directory, err := ReadDirectory(path)
	require.NoError(t, err)
	install(t, cluster, directory, release)
	if clickHouse != "" {
		createClickHouse(t, cluster, clickHouse)
	}
	return Installed{cluster}
}

// Values returns what the control-plane chart rendered.
func (i Installed) Values(t *testing.T) string {
	t.Helper()
	return rendered(t, i.cluster)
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
	require.NoError(t, cluster.applyCRDs(t.Context(), definition))
	installations := cluster.dynamic.Resource(clickHouseResource).Namespace("loco-system")
	_, err := installations.Create(t.Context(), &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "clickhouse.altinity.com/v1", "kind": "Clickhouseinstallations",
		"metadata": map[string]any{"name": "loco-clickhouse"},
		"spec": map[string]any{"configuration": map[string]any{"users": map[string]any{
			"loco_ingest/profile": "loco_ingest",
			"loco_ingest/password": map[string]any{"valueFrom": map[string]any{
				"secretKeyRef": map[string]any{"name": secretName, "key": "password"},
			}},
		}}},
	}}, metav1.CreateOptions{})
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, installations.Delete(context.Background(), "loco-clickhouse", metav1.DeleteOptions{}))
	})
}

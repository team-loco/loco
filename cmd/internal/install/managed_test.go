package install

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	helmcommon "helm.sh/helm/v4/pkg/release/common"
	helmrelease "helm.sh/helm/v4/pkg/release/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/team-loco/loco/internal/platformrelease"
)

func TestCheckManagedAcceptsAClusterFluxInstalledLocoOn(t *testing.T) {
	cluster, release := connect(t), publish(t, firstVersion, nil)
	require.NoError(t, cluster.applyCRDs(t.Context(), []*unstructured.Unstructured{
		object(t, string(crd("helmreleases", helmReleaseResource.Group, "v2"))),
	}))
	releases := cluster.dynamic.Resource(helmReleaseResource).Namespace(foreignSpace)
	_, err := releases.Create(t.Context(), object(t, `{apiVersion: helm.toolkit.fluxcd.io/v2, kind: Helmreleases, `+
		`metadata: {name: platform}, spec: {releaseName: loco-control-plane}}`), metav1.CreateOptions{})
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, releases.Delete(context.Background(), "platform", metav1.DeleteOptions{}))
	})
	require.NoError(t, helm(t, cluster).Releases.Create(&helmrelease.Release{
		Name: ControlPlane, Namespace: platformrelease.Namespace, Version: 1,
		Info: &helmrelease.Info{Status: helmcommon.StatusPendingUpgrade, LastDeployed: time.Now()},
	}))
	deploy(t, cluster, platformrelease.CertManager, "v1.21.3", 1)

	require.ErrorContains(t, cluster.Check(t.Context(), controlPlane(), release), "manages Loco")
	require.NoError(t, cluster.CheckManaged(t.Context(), controlPlane(), release))

	cluster = connect(t)
	deploy(t, cluster, platformrelease.CertManager, "v1.20.9", 1)
	require.ErrorContains(t, cluster.CheckManaged(t.Context(), controlPlane(), release),
		"cert-manager v1.20.9 in namespace foreign was not installed by locoadm and Loco cannot use it")
}

func TestCheckManagedTakesTheMetricsAPIArgoCDApplied(t *testing.T) {
	release := publish(t, firstVersion, nil)
	for namespace, want := range map[string]string{
		platformrelease.Namespace: "",
		"kube-system":             "metrics-server.enabled: false",
	} {
		t.Run(namespace, func(t *testing.T) {
			cluster := connect(t)
			client := cluster.dynamic.Resource(apiServiceResource)
			service, err := client.Create(t.Context(), object(t, fmt.Sprintf(`
apiVersion: apiregistration.k8s.io/v1
kind: APIService
metadata: {name: v1beta1.metrics.k8s.io}
spec:
  group: metrics.k8s.io
  version: v1beta1
  groupPriorityMinimum: 100
  versionPriority: 100
  insecureSkipTLSVerify: true
  service: {name: metrics-server, namespace: %s}
`, namespace)), metav1.CreateOptions{})
			require.NoError(t, err)
			t.Cleanup(func() {
				require.NoError(t, client.Delete(context.Background(), service.GetName(), metav1.DeleteOptions{}))
			})

			require.ErrorContains(t, cluster.Check(t.Context(), worker(), release), "metrics-server.enabled: false")
			err = cluster.CheckManaged(t.Context(), worker(), release)
			if want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, want)
		})
	}
}

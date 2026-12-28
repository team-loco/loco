package install

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"helm.sh/helm/v4/pkg/action"
	helmcommon "helm.sh/helm/v4/pkg/release/common"
	helmrelease "helm.sh/helm/v4/pkg/release/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/team-loco/loco/internal/platformrelease"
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

func TestInstallationNeedsAControlPlaneThatFinishedInstalling(t *testing.T) {
	cluster := connect(t)
	install(t, cluster, controlPlane(), publish(t, firstVersion, nil))
	record := revision(t, cluster)
	record.SetStatus(helmcommon.StatusFailed, "failed")
	require.NoError(t, helm(t, cluster).Releases.Update(record))

	_, err := cluster.Installation(t.Context())
	require.ErrorContains(t, err, "never finished installing; run locoadm install <dir> --kube-context "+testContext)
	require.NoError(t, cluster.CheckVersion(publish(t, nextVersion, nil)))
}

func TestInstallationStopsOnAClusterFluxManages(t *testing.T) {
	cluster := connect(t)
	require.NoError(t, cluster.applyCRDs(t.Context(), []*unstructured.Unstructured{
		object(t, string(crd("helmreleases", helmReleaseResource.Group, "v2"))),
	}))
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

func TestRealChartsOnlyGainTheChecksum(t *testing.T) {
	cluster, release := connect(t), locoRelease(t)
	require.NoError(t, cluster.ApplyObjects(t.Context(), Directory{Objects: []*unstructured.Unstructured{
		secret(t, platformrelease.Namespace, "loco-api-env", "value"),
	}}))
	values := fillIn(t, initialize(t, true)).Values[ControlPlane]
	manifest, err := cluster.render(t.Context(), controlPlaneStep(t), values, release, action.DryRunClient)
	require.NoError(t, err)

	stamped, changed, err := cluster.stampChecksums(t.Context(), platformrelease.Namespace, manifest)
	require.NoError(t, err)
	require.True(t, changed)

	before, err := decodeObjects([]byte(manifest))
	require.NoError(t, err)
	after, err := decodeObjects([]byte(stamped))
	require.NoError(t, err)
	marked := takeChecksums(t, after)
	takeChecksums(t, before)
	require.Contains(t, marked, "Deployment loco-control-plane-api")
	require.Equal(t, before, after)
}

// takeChecksums removes the checksums from Pod templates, with annotations left empty, and names their owners.
func takeChecksums(t *testing.T, objects []*unstructured.Unstructured) []string {
	t.Helper()
	path := strings.Split("spec.template.metadata.annotations", ".")
	var marked []string
	for _, object := range objects {
		annotations, found, err := unstructured.NestedStringMap(object.Object, path...)
		require.NoError(t, err)
		if !found {
			continue
		}
		if annotations[checksumAnnotation] != "" {
			marked = append(marked, object.GetKind()+" "+object.GetName())
		}
		delete(annotations, checksumAnnotation)
		unstructured.RemoveNestedField(object.Object, path...)
		if len(annotations) > 0 {
			require.NoError(t, unstructured.SetNestedStringMap(object.Object, annotations, path...))
		}
	}
	return marked
}

func TestClickHousePasswordsCannotChange(t *testing.T) {
	cluster := connect(t)
	ctx := t.Context()
	changed := []string{"loco-system/unrelated", "loco-system/renamed", "loco-system/loco-clickhouse-operator"}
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

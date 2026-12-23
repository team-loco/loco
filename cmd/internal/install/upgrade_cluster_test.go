package install

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	helmcommon "helm.sh/helm/v4/pkg/release/common"
	helmrelease "helm.sh/helm/v4/pkg/release/v1"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/team-loco/loco/internal/platformrelease"
)

const apiKey = "api"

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
	require.NoError(t, cluster.Apply(t.Context(), controlPlaneStep(t), reused.Values[ControlPlane], next, func() {}))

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
	settings, err := loader.LoadValues(strings.NewReader("certManager: {issuer: {type: selfSigned}}"))
	require.NoError(t, err)
	return loader.MergeMaps(initialize(t).Values[ControlPlane], settings)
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

func TestRealChartsOnlyGainTheChecksum(t *testing.T) {
	cluster, release := connect(t), locoRelease(t)
	require.NoError(t, cluster.ApplyObjects(t.Context(), Directory{Objects: []*unstructured.Unstructured{
		secret(t, platformrelease.Namespace, "loco-api-env", "value"),
	}}))
	manifest, err := cluster.render(
		t.Context(), controlPlaneStep(t), chartValues(t), release, action.DryRunClient)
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

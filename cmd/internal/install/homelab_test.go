package install

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/team-loco/loco/internal/platformrelease"
)

const (
	// homelabNodes is the node count the homelab budget assumes for each DaemonSet.
	homelabNodes           = 2
	clickHouseInstallation = "ClickHouseInstallation"
)

func TestHomelabKeepsObservabilityWithinTwoCPUsAndFourGiB(t *testing.T) {
	cluster, release := connect(t), locoRelease(t)
	directory := initialize(t, true)
	worker, ok := platformrelease.Lookup(Worker)
	require.True(t, ok)

	cpu, memory := resource.Quantity{}, resource.Quantity{}
	for _, step := range []Step{controlPlaneStep(t), {worker}} {
		manifest, err := cluster.render(
			t.Context(), step, homelabValues(t, directory, step.Release), release, action.DryRunClient)
		require.NoError(t, err)
		objects, err := decodeObjects([]byte(manifest))
		require.NoError(t, err)
		for _, object := range objects {
			if observability(object) {
				addRequests(t, object, &cpu, &memory)
			}
		}
	}

	require.Positive(t, cpu.Cmp(resource.MustParse("500m")), "the render holds ClickHouse's requests")
	require.LessOrEqual(t, cpu.Cmp(resource.MustParse("2")), 0, "observability CPU requests: %s", cpu.String())
	require.LessOrEqual(
		t, memory.Cmp(resource.MustParse("4Gi")), 0, "observability memory requests: %s", memory.String())
}

func TestHomelabKeepsSevenDaysOfMetricsAndWholeNumberClickHouseSettings(t *testing.T) {
	cluster, release := connect(t), locoRelease(t)
	values := homelabValues(t, initialize(t, true), ControlPlane)

	env := map[string]string{}
	for _, variable := range apiDeployment(t, cluster, values, release).Spec.Template.Spec.Containers[0].Env {
		env[variable.Name] = variable.Value
	}
	require.Equal(t, "7", env["LOCO_LIMIT_METRIC_RETENTION_DAYS"])
	require.Equal(t, "7", env["LOCO_SYSTEM_RETENTION_DAYS"])

	manifest, err := cluster.render(t.Context(), controlPlaneStep(t), values, release, action.DryRunClient)
	require.NoError(t, err)
	objects, err := decodeObjects([]byte(manifest))
	require.NoError(t, err)
	for _, object := range objects {
		if object.GetKind() != clickHouseInstallation {
			continue
		}
		for _, key := range []string{"settings", "profiles"} {
			settings, _, settingsErr := unstructured.NestedStringMap(object.Object, "spec", "configuration", key)
			require.NoError(t, settingsErr)
			require.NotEmpty(t, settings)
			for name, value := range settings {
				require.Regexp(t, `^[0-9]+$`, value, name)
			}
		}
	}
}

// homelabValues returns the values locoadm init --homelab writes for chart, with the settings it leaves unset.
func homelabValues(t *testing.T, directory Directory, chart string) map[string]any {
	t.Helper()
	settings, err := loader.LoadValues(strings.NewReader("certManager: {issuer: {type: selfSigned}}"))
	require.NoError(t, err)
	return loader.MergeMaps(directory.Values[chart], settings)
}

// observability reports whether object stores or collects logs, metrics or traces.
func observability(object *unstructured.Unstructured) bool {
	switch object.GetKind() {
	case clickHouseInstallation:
		return true
	case "Deployment", "StatefulSet", "DaemonSet":
		for _, part := range []string{"collector", "obs-proxy", "metrics-server", "clickhouse"} {
			if strings.Contains(object.GetName(), part) {
				return true
			}
		}
	}
	return false
}

// addRequests adds the CPU and memory requests of every pod object runs.
func addRequests(t *testing.T, object *unstructured.Unstructured, cpu, memory *resource.Quantity) {
	t.Helper()
	pods := int64(homelabNodes)
	if object.GetKind() != "DaemonSet" {
		pods = 1
		if replicas, found, err := unstructured.NestedFieldNoCopy(object.Object, "spec", "replicas"); found {
			require.NoError(t, err)
			count, isNumber := replicas.(float64)
			require.True(t, isNumber)
			pods = int64(count)
		}
	}
	templates, _, err := unstructured.NestedSlice(object.Object, "spec", "templates", "podTemplates")
	require.NoError(t, err)
	if object.GetKind() != clickHouseInstallation {
		template, _, templateErr := unstructured.NestedMap(object.Object, "spec", "template")
		require.NoError(t, templateErr)
		templates = []any{template}
	}
	for _, template := range templates {
		for _, container := range field[[]any](t, template, "spec", "containers") {
			requests := field[map[string]any](t, container, "resources", "requests")
			for name, total := range map[string]*resource.Quantity{"cpu": cpu, "memory": memory} {
				value, isString := requests[name].(string)
				if !isString {
					continue
				}
				quantity := resource.MustParse(value)
				for range pods {
					total.Add(quantity)
				}
			}
		}
	}
}

// field returns the value at path in object, which must be a map, or the zero value when path is absent.
func field[T any](t *testing.T, object any, path ...string) T {
	t.Helper()
	fields, isMap := object.(map[string]any)
	require.True(t, isMap)
	var zero T
	value, found, err := unstructured.NestedFieldNoCopy(fields, path...)
	require.NoError(t, err)
	if !found {
		return zero
	}
	typed, ok := value.(T)
	require.True(t, ok, "%v holds %T", path, value)
	return typed
}

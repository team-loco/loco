package install

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/chart/common"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/team-loco/loco/cmd/internal/starter"
)

const (
	solversPath = "certManager.issuer.solvers"
	apiHostname = "controlPlaneHostname"
	standIn     = "unset"
)

// placeholderHost matches example.com and the hostnames under it, alone or inside a URL or an email address.
var placeholderHost = regexp.MustCompile(`(?i)(^|[^a-z0-9-])example\.com($|[^a-z0-9.-])`)

// placeholderCredential matches the credentials locoadm init leaves for the operator to fill in.
var placeholderCredential = regexp.MustCompile(`\b(PASSWORD|CLIENT_ID|ACCESS_KEY_ID|SECRET_ACCESS_KEY)\b`)

// regionPaths are the settings that hold the cluster's region code.
var regionPaths = map[string]string{ControlPlane: "platformTelemetry.region", Worker: "global.region"}

// standIns are values that let each Loco chart render before the operator has filled in its required settings.
var standIns = map[string]map[string]any{
	ControlPlane: {
		"certManager":       map[string]any{"issuer": map[string]any{"solvers": []any{map[string]any{}}}},
		apiHostname:         standIn,
		"platformTelemetry": map[string]any{"region": standIn},
		"ui":                map[string]any{"hostname": standIn},
	},
	Worker: {
		// An additional name must be under one of the operator's app domains.
		"certManager": map[string]any{
			"additionalDNSNames": []any{}, "issuer": map[string]any{"solvers": []any{map[string]any{}}},
		},
		"global": map[string]any{"domain": map[string]any{"apps": []any{standIn}}, "region": standIn},
	},
}

// sharedSettings pairs the control plane's settings with the worker's that hold the same value or its URL.
var sharedSettings = []struct{ controlPlane, worker string }{
	{apiHostname, "env.CONTROL_PLANE_URL"},
	{"obsProxy.ingest.hostname", "global.exporter.endpoint"},
	{regionPaths[ControlPlane], regionPaths[Worker]},
	{"api.registry.auth", "registry.auth"},
}

// checkSettings fails when the directory still holds what locoadm init leaves for the operator to fill in, or when
// both charts are on one cluster and disagree on a setting. It names every such setting.
func (c *Cluster) checkSettings(ctx context.Context, directory Directory, release Release) error {
	var unset []string
	merged := map[string]map[string]any{}
	for _, step := range Steps() {
		values, ok := directory.Values[step.Release]
		if !ok {
			continue
		}
		file := step.Release + ".yaml"
		for _, path := range placeholders("", values) {
			unset = append(unset, fmt.Sprintf("%s: %s holds an example.com hostname", file, path))
		}
		if step.prerequisite() {
			continue
		}
		content, err := c.chart(ctx, step, release)
		if err != nil {
			return err
		}
		settings := loader.MergeMaps(content.Values, values)
		merged[step.Release] = settings
		for _, path := range requiredSettings(step, settings) {
			if isEmpty(settings, path) {
				unset = append(unset, fmt.Sprintf("%s: %s is empty", file, path))
			}
		}
		missing, err := c.missingSolvers(ctx, step, values, release)
		if err != nil {
			return err
		}
		if missing {
			unset = append(unset, fmt.Sprintf("%s: %s is empty; see %s", file, solversPath, starter.SolversURL))
		}
	}
	unset = append(unset, directory.placeholders...)
	if len(unset) > 0 {
		return errors.New("set these values before installing:\n" + strings.Join(unset, "\n"))
	}
	if different := differences(merged[ControlPlane], merged[Worker]); len(different) > 0 {
		return errors.New("make these values agree before installing:\n" + strings.Join(different, "\n"))
	}
	return nil
}

// requiredSettings lists the settings a Loco chart refuses to render without.
func requiredSettings(step Step, settings map[string]any) []string {
	if step.Release == Worker {
		return []string{regionPaths[Worker], "global.domain.apps"}
	}
	paths := []string{apiHostname}
	if enabled(settings, "ui") {
		paths = append(paths, "ui.hostname")
	}
	if enabled(settings, "platformTelemetry") {
		paths = append(paths, regionPaths[ControlPlane])
	}
	return paths
}

// enabled reports whether the component of a chart's values is on.
func enabled(settings map[string]any, component string) bool {
	on, _, err := unstructured.NestedBool(settings, component, "enabled")
	return err == nil && on
}

// isEmpty reports whether a chart's values hold nothing at a dotted path.
func isEmpty(settings map[string]any, path string) bool {
	value, _, err := unstructured.NestedFieldNoCopy(settings, strings.Split(path, ".")...)
	if err != nil || value == nil || value == "" {
		return true
	}
	list, isList := value.([]any)
	return isList && len(list) == 0
}

// differences lists the shared settings on which the two Loco charts of one cluster disagree.
func differences(controlPlane, worker map[string]any) []string {
	var found []string
	for _, shared := range sharedSettings {
		want, have := setting(controlPlane, shared.controlPlane), setting(worker, shared.worker)
		if want == "" || have == "" {
			continue
		}
		value := have
		if address, err := url.Parse(have); err == nil && address.Host != "" {
			value = address.Hostname()
			// A worker can reach the control plane beside it at its Service.
			if inCluster(value) {
				continue
			}
		}
		if !strings.EqualFold(value, want) {
			found = append(found, fmt.Sprintf("%s.yaml: %s is %s, and %s in %s.yaml is %s",
				ControlPlane, shared.controlPlane, want, shared.worker, Worker, have))
		}
	}
	return found
}

// inCluster reports whether host is the name of a Kubernetes Service.
func inCluster(host string) bool {
	host = strings.TrimSuffix(host, ".cluster.local")
	return !strings.Contains(host, ".") || strings.HasSuffix(host, ".svc")
}

// setting returns the string at a dotted path of a chart's values, empty when it holds none.
func setting(values map[string]any, path string) string {
	value, _, err := unstructured.NestedString(values, strings.Split(path, ".")...)
	if err != nil {
		return ""
	}
	return value
}

// secretPlaceholders names the keys of a Secret that hold a placeholder, in order, and never quotes their values.
func secretPlaceholders(secret *corev1.Secret) []string {
	var found []string
	for _, key := range slices.Sorted(maps.Keys(secret.Data)) {
		if placeholderHost.Match(secret.Data[key]) {
			found = append(found, key+" holds an example.com hostname")
		} else if match := placeholderCredential.Find(secret.Data[key]); match != nil {
			found = append(found, fmt.Sprintf("%s holds the placeholder %s", key, match))
		}
	}
	return found
}

// solverSecrets reports whether a solver of the operator's values names a Secret, such as an API token.
func solverSecrets(value any) bool {
	switch current := value.(type) {
	case []any:
		return slices.ContainsFunc(current, solverSecrets)
	case map[string]any:
		for key, nested := range current {
			if strings.HasSuffix(key, "SecretRef") || solverSecrets(nested) {
				return true
			}
		}
	}
	return false
}

// placeholders returns the paths of the strings holding an example.com hostname, in order.
func placeholders(path string, value any) []string {
	var found []string
	switch current := value.(type) {
	case string:
		if placeholderHost.MatchString(current) {
			found = append(found, path)
		}
	case []any:
		for index, item := range current {
			found = append(found, placeholders(fmt.Sprintf("%s[%d]", path, index), item)...)
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(current)) {
			found = append(found, placeholders(strings.TrimPrefix(path+"."+key, "."), current[key])...)
		}
	}
	return found
}

// missingSolvers reports whether the chart creates an ACME issuer that has no solvers. The chart refuses to
// render without one, or without its required settings, so it renders with stand-ins and looks for the issuer.
func (c *Cluster) missingSolvers(
	ctx context.Context,
	step Step,
	values map[string]any,
	release Release,
) (bool, error) {
	if solvers, err := common.Values(values).PathValue(solversPath); err == nil {
		if list, ok := solvers.([]any); ok && len(list) > 0 {
			return false, nil
		}
	}
	manifest, err := c.render(ctx, step, loader.MergeMaps(values, standIns[step.Release]), release, action.DryRunClient)
	if err != nil {
		return false, err
	}
	objects, err := decodeObjects([]byte(manifest))
	if err != nil {
		return false, fmt.Errorf("read the rendered %s: %w", step.Release, err)
	}
	for _, object := range objects {
		if object.GetKind() != "ClusterIssuer" {
			continue
		}
		if spec, ok := object.Object["spec"].(map[string]any); ok && spec["acme"] != nil {
			return true, nil
		}
	}
	return false, nil
}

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
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/team-loco/loco/cmd/internal/gitops"
)

const solversPath = "certManager.issuer.solvers"

// placeholderHost matches example.com and the hostnames under it, alone or inside a URL or an email address.
var placeholderHost = regexp.MustCompile(`(?i)(^|[^a-z0-9-])example\.com($|[^a-z0-9.-])`)

// placeholderCredential matches the credentials locoadm init leaves for the operator to fill in.
var placeholderCredential = regexp.MustCompile(
	`(?:^|[^A-Z_])(PASSWORD|CLIENT_ID|ACCESS_KEY_ID|SECRET_ACCESS_KEY)(?:$|[^A-Z_])`)

// regionPaths are the settings locoadm init leaves empty for the cluster's region code.
var regionPaths = map[string]string{ControlPlane: "platformTelemetry.region", Worker: "global.region"}

// sharedSettings pairs the control plane's settings with the worker's that hold the same value or its URL.
var sharedSettings = []struct{ controlPlane, worker string }{
	{"controlPlaneHostname", "env.CONTROL_PLANE_URL"},
	{"obsProxy.ingest.hostname", "global.exporter.endpoint"},
	{regionPaths[ControlPlane], regionPaths[Worker]},
	{"api.registry.auth", "registry.auth"},
}

// checkSettings fails when the directory still holds what locoadm init leaves for the operator to fill in, or when
// both charts are on one cluster and disagree on a setting. It names every such setting.
func (c *Cluster) checkSettings(ctx context.Context, directory Directory, release Release) error {
	var unset []string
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
		if region, ok := setting(values, regionPaths[step.Release]); ok && region == "" {
			unset = append(unset, fmt.Sprintf("%s: %s is empty", file, regionPaths[step.Release]))
		}
		missing, err := c.missingSolvers(ctx, step, values, release)
		if err != nil {
			return err
		}
		if missing {
			unset = append(unset, fmt.Sprintf("%s: %s is empty; see %s", file, solversPath, gitops.SolversURL))
		}
	}
	unset = append(unset, directory.placeholders...)
	if len(unset) > 0 {
		return errors.New("set these values before installing:\n" + strings.Join(unset, "\n"))
	}
	if different := differences(directory); len(different) > 0 {
		return errors.New("make these values agree before installing:\n" + strings.Join(different, "\n"))
	}
	return nil
}

// differences lists the shared settings on which the directory's two Loco charts disagree.
func differences(directory Directory) []string {
	var found []string
	for _, shared := range sharedSettings {
		want, hasControlPlane := setting(directory.Values[ControlPlane], shared.controlPlane)
		have, hasWorker := setting(directory.Values[Worker], shared.worker)
		if !hasControlPlane || !hasWorker {
			continue
		}
		value := have
		if address, err := url.Parse(have); err == nil && address.Host != "" {
			value = address.Hostname()
		}
		// A worker can reach the control plane beside it at its Service.
		inCluster := strings.Contains(value, ".svc")
		if !inCluster && !strings.EqualFold(value, want) {
			found = append(found, fmt.Sprintf("%s.yaml: %s is %s, and %s in %s.yaml is %s",
				ControlPlane, shared.controlPlane, want, shared.worker, Worker, have))
		}
	}
	return found
}

// setting returns the string at a dotted path of an operator's values.
func setting(values map[string]any, path string) (string, bool) {
	value, found, err := unstructured.NestedString(values, strings.Split(path, ".")...)
	return value, err == nil && found
}

// secretPlaceholders names the keys of a Secret that hold a placeholder, in order, and never quotes their values.
func secretPlaceholders(object *unstructured.Unstructured) ([]string, error) {
	if object.GetKind() != kindSecret {
		return nil, nil
	}
	secret, err := secretOf(object)
	if err != nil {
		return nil, err
	}
	var found []string
	for _, key := range slices.Sorted(maps.Keys(secret.Data)) {
		if placeholderHost.Match(secret.Data[key]) {
			found = append(found, key+" holds an example.com hostname")
		} else if match := placeholderCredential.FindSubmatch(secret.Data[key]); match != nil {
			found = append(found, fmt.Sprintf("%s holds the placeholder %s", key, match[1]))
		}
	}
	return found, nil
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
// render without one, or without a region, so it renders with stand-ins and looks for the issuer.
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
	table, region, _ := strings.Cut(regionPaths[step.Release], ".")
	manifest, err := c.render(ctx, step, loader.MergeMaps(values, map[string]any{
		"certManager": map[string]any{"issuer": map[string]any{"solvers": []any{map[string]any{}}}},
		table:         map[string]any{region: "unset"},
	}), release, action.DryRunClient)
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

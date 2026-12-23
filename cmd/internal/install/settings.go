package install

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/chart/common"
	"helm.sh/helm/v4/pkg/chart/v2/loader"

	"github.com/team-loco/loco/cmd/internal/gitops"
)

const solversPath = "certManager.issuer.solvers"

// placeholderHost matches example.com and the hostnames under it, alone or inside a URL or an email address.
var placeholderHost = regexp.MustCompile(`(?i)(^|[^a-z0-9-])example\.com($|[^a-z0-9.-])`)

// checkSettings fails when the operator's values still hold what locoadm init leaves for them to fill in, and
// names every such setting.
func (c *Cluster) checkSettings(ctx context.Context, directory Directory, release Release) error {
	var unset []string
	for _, step := range Steps() {
		values, ok := directory.Values[step.Release]
		if !ok {
			continue
		}
		file := step.Release
		for _, path := range placeholders("", values) {
			unset = append(unset, fmt.Sprintf("%s: %s holds an example.com hostname", file, path))
		}
		if step.prerequisite() {
			continue
		}
		missing, err := c.missingSolvers(ctx, step, values, release)
		if err != nil {
			return err
		}
		if missing {
			unset = append(unset, fmt.Sprintf("%s: %s is empty; see %s", file, solversPath, gitops.SolversURL))
		}
	}
	if len(unset) > 0 {
		return errors.New("set these values before installing:\n" + strings.Join(unset, "\n"))
	}
	return nil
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
// render without one, so it renders with a stand-in and looks for the issuer.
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
	manifest, err := c.render(ctx, step, loader.MergeMaps(values, map[string]any{
		"certManager": map[string]any{"issuer": map[string]any{"solvers": []any{map[string]any{}}}},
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

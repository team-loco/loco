package install

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"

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

	proxyProtocolMode = "gateway.proxyProtocol.mode"
	agentAddress      = "agent.controlPlaneAddress"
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

// sharedSettings pairs the control plane's settings with the worker's that hold the same value or its URL. A worker
// on its own cluster has its own region.
var sharedSettings = []struct {
	controlPlane, worker string
	sameCluster          bool
}{
	{apiHostname, "env.CONTROL_PLANE_URL", false},
	{"obsProxy.ingest.hostname", "global.exporter.endpoint", false},
	{regionPaths[ControlPlane], regionPaths[Worker], true},
	{"api.registry.auth", "registry.auth", false},
}

// CheckDirectories fails when a directory, keyed by its path, still holds what locoadm init leaves for the operator
// to fill in, or when a worker disagrees on a shared setting with its control plane: the one in its directory, or
// else the only one among them. It names every such setting.
func (c *Charts) CheckDirectories(ctx context.Context, directories map[string]Directory, release Release) error {
	var unset []string
	controlPlanes, workers := map[string]chartValues{}, map[string]chartValues{}
	for _, path := range slices.Sorted(maps.Keys(directories)) {
		found, merged, err := c.unsetSettings(ctx, directories[path], release)
		if err != nil {
			return inDirectoryError(path, err)
		}
		for _, line := range found {
			unset = append(unset, inDirectory(path, line))
		}
		if values, ok := merged[ControlPlane]; ok {
			controlPlanes[path] = chartValues{inDirectory(path, ControlPlane+".yaml"), values}
		}
		if values, ok := merged[Worker]; ok {
			workers[path] = chartValues{inDirectory(path, Worker+".yaml"), values}
		}
	}
	if len(unset) > 0 {
		return errors.New("set these values before installing:\n" + strings.Join(unset, "\n"))
	}
	if different := compareWorkers(controlPlanes, workers); len(different) > 0 {
		return errors.New("make these values agree before installing:\n" + strings.Join(different, "\n"))
	}
	return nil
}

// CheckRender renders the charts of each directory, keyed by its path, with its values, and fails at the first one
// that refuses them, such as a value its schema rejects. install finds the same when it checks the cluster.
func (c *Charts) CheckRender(ctx context.Context, directories map[string]Directory, release Release) error {
	for _, path := range slices.Sorted(maps.Keys(directories)) {
		directory := directories[path]
		for _, step := range Steps() {
			if !step.Enabled(directory) {
				continue
			}
			if _, err := c.render(ctx, step, directory.Values[step.Release], release); err != nil {
				return fmt.Errorf("%s: %w", inDirectory(path, step.Release+".yaml"), err)
			}
		}
	}
	return nil
}

// compareWorkers lists the shared settings on which each worker disagrees with its control plane: the one in its
// directory, or else the only one. With several control planes, a worker without one in its directory has none.
func compareWorkers(controlPlanes, workers map[string]chartValues) []string {
	var found, unmatched []string
	for _, path := range slices.Sorted(maps.Keys(workers)) {
		if controlPlane, ok := controlPlanes[path]; ok {
			found = append(found, differences(controlPlane, workers[path], true)...)
			continue
		}
		switch len(controlPlanes) {
		case 0:
		case 1:
			for _, controlPlane := range controlPlanes {
				found = append(found, differences(controlPlane, workers[path], false)...)
			}
		default:
			unmatched = append(unmatched, path)
		}
	}
	if len(unmatched) > 0 {
		found = append(found, fmt.Sprintf(
			"the directories %s hold one control plane each; check one installation's directories to compare "+
				"the workers in %s with their control plane",
			strings.Join(slices.Sorted(maps.Keys(controlPlanes)), ", "), strings.Join(unmatched, ", ")))
	}
	return found
}

// inDirectory prefixes a line that starts with a file of the directory at path with that path.
func inDirectory(path, line string) string {
	if path == "." {
		return line
	}
	return path + "/" + line
}

// inDirectoryError names the directory at path in err.
func inDirectoryError(path string, err error) error {
	if path == "." {
		return err
	}
	return fmt.Errorf("%s: %w", path, err)
}

// unsetSettings names what the directory still holds of what locoadm init leaves for the operator to fill in, each
// line starting with its file. It returns the values of the directory's Loco charts merged with the charts' defaults.
func (c *Charts) unsetSettings(
	ctx context.Context,
	directory Directory,
	release Release,
) ([]string, map[string]map[string]any, error) {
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
			return nil, nil, err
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
			return nil, nil, err
		}
		if missing {
			unset = append(unset, fmt.Sprintf("%s: %s is empty; see %s", file, solversPath, starter.SolversURL))
		}
	}
	return append(unset, directory.placeholders...), merged, nil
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

// chartValues are the values of a Loco chart and the file messages name them by.
type chartValues struct {
	file   string
	values map[string]any
}

// differences lists the shared settings on which a control plane and a worker disagree. sameCluster is set when they
// are on one cluster.
func differences(controlPlane, worker chartValues, sameCluster bool) []string {
	var found []string
	if sameCluster {
		found = append(found, unreachableGateway(controlPlane, worker)...)
	}
	for _, shared := range sharedSettings {
		if shared.sameCluster && !sameCluster {
			continue
		}
		want, have := setting(controlPlane.values, shared.controlPlane), setting(worker.values, shared.worker)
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
			found = append(found, fmt.Sprintf("%s: %s is %s, and %s in %s is %s",
				controlPlane.file, shared.controlPlane, want, shared.worker, worker.file, have))
		}
	}
	return found
}

// unreachableGateway names what keeps the agent from the control plane's gateway when agent.controlPlaneAddress is a
// Service. Any other address passes.
func unreachableGateway(controlPlane, worker chartValues) []string {
	address := setting(worker.values, agentAddress)
	host, port, err := net.SplitHostPort(address)
	if err != nil || !inCluster(host) {
		return nil
	}
	create, _, err := unstructured.NestedBool(controlPlane.values, "gateway", "create")
	create = create && err == nil
	service := gatewayAddress(controlPlane.values)
	if net.JoinHostPort(strings.TrimSuffix(host, ".cluster.local"), port) != service {
		if !create {
			return nil
		}
		return []string{fmt.Sprintf("%s: %s is %s, and the gateway of %s is at %s",
			worker.file, agentAddress, address, controlPlane.file, service)}
	}
	var reason string
	mode := setting(controlPlane.values, proxyProtocolMode)
	switch {
	case !create:
		reason = "gateway.create is false"
	case !enabled(controlPlane.values, "certManager") && setting(controlPlane.values, "gateway.tlsSecretName") == "":
		reason = "the gateway serves no TLS, with certManager.enabled false and gateway.tlsSecretName empty"
	case mode != "":
		reason = fmt.Sprintf("%s is %s, which admits only the load balancer to the gateway", proxyProtocolMode, mode)
	default:
		return nil
	}
	return []string{fmt.Sprintf("%s: %s; remove %s from %s", controlPlane.file, reason, agentAddress, worker.file)}
}

// gatewayAddress is the Service of the control plane's gateway and its HTTPS port. Envoy Gateway gives the Service the
// Gateway's name unless gateway.service.name is set.
func gatewayAddress(controlPlane map[string]any) string {
	name := cmp.Or(setting(controlPlane, "gateway.service.name"), setting(controlPlane, "gateway.name"))
	return name + "." + setting(controlPlane, "gatewayNamespace") + ".svc:443"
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
func (c *Charts) missingSolvers(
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
	manifest, err := c.render(ctx, step, loader.MergeMaps(values, standIns[step.Release]), release)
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

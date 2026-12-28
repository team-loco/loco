package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/team-loco/loco/internal/downloadretry"
	"github.com/team-loco/loco/internal/platformrelease"
)

const (
	gatewayName     = "gateway"
	fieldVersion    = "version"
	fieldCoreCommit = "coreCommit"
	platformName    = "platform"
)

const crdVersions = "tools/platform-release/crds.yaml"
const gatewayChart = "gateway-helm"

// upstreamCharts are the charts the bundle mirrors from their own repositories, each pinned by a
// file holding its repository, chart and version.
var upstreamCharts = []struct{ name, path, repository string }{
	{"cert-manager-chart", "charts/cert-manager.yaml", "charts/cert-manager"},
	{cloudNativePGChart, "charts/cloudnative-pg.yaml", "charts/cloudnative-pg"},
}

type artifact struct {
	name, version string
	data          []byte
	config        any
	mediaType     string
}

func (t *tool) stringValue(manifestPath, key string) (string, error) {
	value, err := t.value(manifestPath, key, "")
	if err != nil {
		return "", err
	}
	result, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("%s %s must be a string", manifestPath, key)
	}
	return result, nil
}

// versions returns the versions the source pins of the Gateway CRD bundle and mirrored charts.
func (t *tool) versions() (map[string]string, error) {
	crds, err := t.stringValue(crdVersions, gatewayName)
	if err != nil {
		return nil, err
	}
	if err = validateVersion(crds); err != nil {
		return nil, err
	}
	result := map[string]string{platformrelease.GatewayCRDs: crds}
	for _, upstream := range upstreamCharts {
		if result[upstream.name], err = t.stringValue(upstream.path, fieldVersion); err != nil {
			return nil, err
		}
	}
	gateway, err := t.gateway("")
	if err != nil {
		return nil, err
	}
	gatewayVersion, ok := gateway[fieldVersion].(string)
	if !ok {
		return nil, errors.New("gateway dependency version must be a string")
	}
	result["gateway-chart"] = gatewayVersion
	return result, nil
}

func repositories(repository string) map[string]string {
	result := map[string]string{}
	for _, name := range charts {
		result[name] = repository + "/charts/" + name
	}
	result[platformrelease.GatewayCRDs] = repository + "/crds/" + gatewayName
	for _, upstream := range upstreamCharts {
		result[upstream.name] = repository + "/" + upstream.repository
	}
	result["gateway-chart"] = repository + "/charts/gateway-helm"
	result[platformName] = repository + "/platform"
	return result
}

// staleGatewayCRDs reports whether the gateway-helm dependency changed since base without a higher version of the
// CRD bundle made from it.
func (t *tool) staleGatewayCRDs(base string) (bool, error) {
	old, err := t.value(crdVersions, gatewayName, base)
	if err != nil || old == nil {
		return false, err
	}
	before, err := t.gateway(base)
	if err != nil {
		return false, err
	}
	after, err := t.gateway("")
	if err != nil || bytes.Equal(encoded(before), encoded(after)) {
		return false, err
	}
	previous, ok := old.(string)
	if !ok {
		return false, errors.New("old CRD version must be a string")
	}
	current, err := t.stringValue(crdVersions, gatewayName)
	if err != nil {
		return false, err
	}
	order, err := compareVersions(current, previous)
	return order <= 0, err
}

func gatewayCRDs(data []byte) ([]byte, error) {
	entries, err := archiveFiles(data)
	if err != nil {
		return nil, err
	}
	output := releaseFiles{}
	for name, data := range entries {
		if strings.Contains(name, "/crds/crds/") &&
			(strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml")) {
			output[path.Base(name)] = data
		}
	}
	if len(output) == 0 {
		return nil, errors.New("gateway dependency contains no CRDs")
	}
	names := make([]string, 0, len(output))
	for name := range output {
		names = append(names, name)
	}
	slices.Sort(names)
	output["kustomization.yaml"] = encoded(
		object{
			fieldAPIVersion:     "kustomize.config.k8s.io/v1beta1",
			fieldKind:           kindKustomization,
			"resources":         names,
			"commonAnnotations": object{"kustomize.toolkit.fluxcd.io/prune": "disabled"},
		},
	)
	return archive(output)
}

// packagedArtifacts packages the Gateway CRD bundle and mirrored charts, each at the version the source pins.
func (t *tool) packagedArtifacts(directory, commit string) ([]artifact, error) {
	pinned, err := t.versions()
	if err != nil {
		return nil, err
	}
	if _, checkErr := t.run("mise", "run", "helm:deps"); checkErr != nil {
		return nil, checkErr
	}
	result := []artifact{}
	for _, upstream := range upstreamCharts {
		mirrored, pullErr := t.pullUpstream(directory, upstream.name, upstream.path, pinned[upstream.name])
		if pullErr != nil {
			return nil, pullErr
		}
		result = append(result, mirrored)
	}
	data, err := os.ReadFile(
		filepath.Join(t.root, "charts", "loco-worker", "charts", "gateway-helm-"+pinned["gateway-chart"]+".tgz"),
	)
	if err != nil {
		return nil, err
	}
	result = append(
		result,
		artifact{
			"gateway-chart",
			pinned["gateway-chart"],
			data,
			object{fieldName: gatewayChart, fieldVersion: pinned["gateway-chart"]},
			helmLayerType,
		},
	)
	crds, err := gatewayCRDs(data)
	if err != nil {
		return nil, err
	}
	version := pinned[platformrelease.GatewayCRDs]
	return append(result, artifact{
		platformrelease.GatewayCRDs, version, crds,
		object{fieldVersion: version, fieldCoreCommit: commit}, layerType,
	}), nil
}

func (t *tool) gateway(ref string) (object, error) {
	dependencies, err := t.value("charts/loco-worker/Chart.yaml", "dependencies", ref)
	if err != nil {
		return nil, err
	}
	entries, ok := dependencies.([]any)
	if !ok {
		return nil, errors.New("worker chart dependencies must be a list")
	}
	for _, value := range entries {
		dependency, ok := value.(map[string]any)
		if !ok {
			return nil, errors.New("chart dependency must be an object")
		}
		if dependency[fieldName] == gatewayChart {
			return dependency, nil
		}
	}
	return nil, errors.New("worker chart has no gateway-helm dependency")
}

// pullUpstream downloads the chart the settings file pins, as the artifact name.
func (t *tool) pullUpstream(directory, name, settingsPath, version string) (artifact, error) {
	value, err := t.value(settingsPath, "", "")
	if err != nil {
		return artifact{}, err
	}
	settings, ok := value.(map[string]any)
	if !ok {
		return artifact{}, fmt.Errorf("%s must be an object", settingsPath)
	}
	chart, ok := settings["chart"].(string)
	if !ok {
		return artifact{}, fmt.Errorf("%s chart must be a string", settingsPath)
	}
	repository, ok := settings["repository"].(string)
	if !ok {
		return artifact{}, fmt.Errorf("%s repository must be a string", settingsPath)
	}
	err = downloadretry.Do(t.ctx, chart, func() error {
		_, pullErr := t.run(
			"helm", "pull", chart, "--repo", repository, "--version", version, "--destination", directory,
		)
		return pullErr
	})
	if err != nil {
		return artifact{}, err
	}
	data, err := os.ReadFile(filepath.Join(directory, chart+"-"+version+".tgz"))
	if err != nil {
		return artifact{}, err
	}
	return artifact{
		name:      name,
		version:   version,
		data:      data,
		config:    object{fieldName: chart, fieldVersion: version},
		mediaType: helmLayerType,
	}, nil
}

// Package platformrelease describes the Helm charts and the CRD bundle a Loco release is made of. The Flux bundle and
// locoadm install the same ones with the same values.
package platformrelease

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const (
	CertManager   = "cert-manager"
	EnvoyGateway  = "envoy-gateway"
	CloudNativePG = "cloudnative-pg"
	ControlPlane  = "loco-control-plane"
	Worker        = "loco-worker"

	// Namespace holds the Loco charts and Envoy Gateway.
	Namespace = "loco-system"

	fieldEnabled = "enabled"
	fieldImage   = "image"
	fieldType    = "type"
	fieldCRDs    = "crds"

	//nolint:lll // Renovate matches the reference on one line.
	envoyGatewayImage = "docker.io/envoyproxy/gateway:v1.10.1@sha256:2a44052a88f02ae07e693543b19f88a8b800e6487433b9ec63d3eefff05cf9fd"

	imageAgent      = "agent"
	imageController = "controller"
	imageBuilder    = "builder"
	imageObsProxy   = "obs-proxy"
	imageAPI        = "api"
	imageUI         = "ui"
)

// Images are the components a release publishes a container image for.
var Images = []string{imageAgent, imageController, imageBuilder, imageObsProxy, imageAPI, imageUI}

// GatewayCRDs is the artifact holding the Gateway API and Envoy Gateway CRDs.
const GatewayCRDs = "loco-gateway-crd"

// Chart is one Helm release of an installation.
type Chart struct {
	Release, Namespace string
	// Artifact is the chart's name among the release's artifacts.
	Artifact string
	// AppliesCRDs is set when the CRDs in the chart's crds/ directories are applied on install and upgrade.
	AppliesCRDs bool
}

// Charts lists every chart in the order an installation needs them.
var Charts = []Chart{
	{Release: CertManager, Namespace: CertManager, Artifact: "cert-manager-chart", AppliesCRDs: true},
	{Release: EnvoyGateway, Namespace: Namespace, Artifact: "gateway-chart"},
	{Release: CloudNativePG, Namespace: "cnpg-system", Artifact: "cloudnative-pg-chart"},
	{Release: ControlPlane, Namespace: Namespace, Artifact: "loco-control-plane", AppliesCRDs: true},
	{Release: Worker, Namespace: Namespace, Artifact: "loco-worker"},
}

// Lookup returns the chart a Helm release installs.
func Lookup(release string) (Chart, bool) {
	for _, chart := range Charts {
		if chart.Release == release {
			return chart, true
		}
	}
	return Chart{}, false
}

var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// ValidateImages requires a digest-pinned reference for every image.
func ValidateImages(images map[string]string) error {
	for _, name := range Images {
		reference, ok := images[name]
		if !ok {
			return fmt.Errorf("missing image %s", name)
		}
		if _, digest, _ := strings.Cut(reference, "@"); !digestPattern.MatchString(digest) {
			return errors.New("image reference must contain a sha256 digest")
		}
	}
	return nil
}

// Values returns the values a release sets on the chart, which override an operator's. The images have
// passed ValidateImages.
func (c Chart) Values(version, commit string, images map[string]string) map[string]any {
	image := func(name string) map[string]any {
		repository, digest, _ := strings.Cut(images[name], "@")
		return map[string]any{"repository": repository, "tag": "sha-" + commit + "@" + digest}
	}
	switch c.Release {
	case CertManager:
		return map[string]any{fieldCRDs: map[string]any{fieldEnabled: true, "keep": true}}
	case EnvoyGateway:
		return map[string]any{
			fieldCRDs: map[string]any{fieldEnabled: false},
			"global": map[string]any{
				"images": map[string]any{"envoyGateway": map[string]any{fieldImage: envoyGatewayImage}},
			},
			"config": map[string]any{
				"envoyGateway": map[string]any{
					"extensionApis": map[string]any{"enableBackend": true},
					"provider": map[string]any{
						fieldType:    "Kubernetes",
						"kubernetes": map[string]any{"deploy": map[string]any{fieldType: "GatewayNamespace"}},
					},
				},
			},
		}
	case ControlPlane:
		return map[string]any{
			"api":      map[string]any{fieldImage: image(imageAPI), "releaseVersion": version},
			"ui":       map[string]any{fieldImage: image(imageUI)},
			"obsProxy": map[string]any{fieldImage: image(imageObsProxy)},
		}
	case Worker:
		return map[string]any{
			"agent":        map[string]any{fieldImage: image(imageAgent), "releaseVersion": version},
			"controller":   map[string]any{fieldImage: image(imageController)},
			"builds":       map[string]any{"builderImage": image(imageBuilder)},
			"gateway-helm": map[string]any{fieldEnabled: false},
		}
	default:
		return map[string]any{}
	}
}

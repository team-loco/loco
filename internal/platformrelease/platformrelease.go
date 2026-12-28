// Package platformrelease describes the Helm charts and the CRD bundle a Loco release is made of.
package platformrelease

const (
	CertManager   = "cert-manager"
	EnvoyGateway  = "envoy-gateway"
	CloudNativePG = "cloudnative-pg"
	ControlPlane  = "loco-control-plane"
	Worker        = "loco-worker"

	// Namespace holds the Loco charts and Envoy Gateway.
	Namespace = "loco-system"

	fieldEnabled = "enabled"
	fieldType    = "type"
	fieldCRDs    = "crds"
)

// LocalVersion is the version of every release from source.
const LocalVersion = "0.0.0-local"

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

// Values returns the values Loco fixes on a third-party chart, which override an operator's. The Loco charts hold
// theirs as defaults.
func (c Chart) Values() map[string]any {
	switch c.Release {
	case CertManager:
		return map[string]any{fieldCRDs: map[string]any{fieldEnabled: true, "keep": true}}
	case EnvoyGateway:
		return map[string]any{
			fieldCRDs: map[string]any{fieldEnabled: false},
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
	default:
		return map[string]any{}
	}
}

package controller

import (
	"maps"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"k8s.io/apimachinery/pkg/labels"

	"github.com/team-loco/loco/controller/internal/isolation"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
)

func TestWorkspacePolicyAllowsOtherEnvironmentsButNotOtherWorkspaces(t *testing.T) {
	const otherEnvironment = "another-environment"
	app := testPlacement()
	reconciler := &PlacementReconciler{

		Telemetry: testTelemetry(),
	}
	policies := reconciler.workspaceNetworkPolicies(app, isolation.EgressExclusions{})
	for _, policy := range policies {
		if *policy.Name != policyWorkspaceAccess {
			continue
		}
		selectors := []map[string]string{
			policy.Spec.Ingress[0].From[0].NamespaceSelector.MatchLabels,
			policy.Spec.Egress[0].To[0].NamespaceSelector.MatchLabels,
		}
		for _, selection := range selectors {
			selector := labels.SelectorFromSet(selection)
			for _, tc := range []struct {
				workspace, environment string
				managed                bool
				want                   bool
			}{
				{app.Spec.WorkspaceID, app.Spec.EnvironmentID, true, true},
				{app.Spec.WorkspaceID, otherEnvironment, true, true},
				{"another-workspace", otherEnvironment, true, false},
				{app.Spec.WorkspaceID, otherEnvironment, false, false},
			} {
				namespace := labels.Set{
					locolabels.LabelWorkspaceID:   tc.workspace,
					locolabels.LabelEnvironmentID: tc.environment,
				}
				if tc.managed {
					namespace[locolabels.LabelManagedBy] = locolabels.ControllerManagedBy
					namespace[locolabels.LabelLocoApp] = namespaceAppLabelValue
				}
				if got := selector.Matches(namespace); got != tc.want {
					t.Errorf("namespace %v matched=%v want %v", namespace, got, tc.want)
				}
			}
		}
		return
	}
	t.Fatal("workspace access policy missing")
}

func TestWorkloadsReachTheGatewayThatServesPublicHostnames(t *testing.T) {
	reconciler := &PlacementReconciler{
		Telemetry: testTelemetry(), Gateway: testGateway, LocoNamespace: testNamespace,
		GatewayPodPorts: []int32{10080, 10443},
	}
	for _, policy := range reconciler.workspaceNetworkPolicies(testPlacement(), isolation.EgressExclusions{}) {
		if *policy.Name != policyGatewayEgress {
			continue
		}
		if len(policy.Spec.PodSelector.MatchLabels) != 0 || len(policy.Spec.PodSelector.MatchExpressions) != 0 {
			t.Errorf("gateway egress selects %+v, want every pod in the environment", policy.Spec.PodSelector)
		}
		if len(policy.Spec.Egress) != 1 || len(policy.Spec.Egress[0].To) != 1 {
			t.Fatalf("gateway egress rules = %+v", policy.Spec.Egress)
		}
		rule := policy.Spec.Egress[0]
		peer := rule.To[0]
		wantPods := map[string]string{labelGatewayName: testGateway, labelGatewayNamespace: testNamespace}
		if !maps.Equal(peer.PodSelector.MatchLabels, wantPods) ||
			peer.NamespaceSelector.MatchLabels[labelNamespaceName] != testNamespace {
			t.Errorf(
				"gateway egress reaches %+v in %+v, want the gateway's proxy pods",
				peer.PodSelector,
				peer.NamespaceSelector,
			)
		}
		var ports []int32
		for _, port := range rule.Ports {
			if *port.Protocol != corev1.ProtocolTCP {
				t.Errorf("gateway egress port %+v is not TCP", port)
			}
			ports = append(ports, port.Port.IntVal)
		}
		if !slices.Equal(ports, reconciler.GatewayPodPorts) {
			t.Errorf("gateway egress ports = %v, want %v", ports, reconciler.GatewayPodPorts)
		}
		return
	}
	t.Fatal("no gateway egress policy")
}

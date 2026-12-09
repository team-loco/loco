package controller

import (
	"encoding/json"
	corev1 "k8s.io/api/core/v1"
	"maps"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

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
	var selectors []map[string]string
	for _, policy := range reconciler.workspaceNetworkPolicies(app, isolation.EgressExclusions{}) {
		switch *policy.Name {
		case policyWorkspaceAccess:
			selectors = append(selectors, policy.Spec.Ingress[0].From[0].NamespaceSelector.MatchLabels)
		case policyWorkspaceEgress:
			selectors = append(selectors, policy.Spec.Egress[0].To[0].NamespaceSelector.MatchLabels)
		}
	}
	if len(selectors) != 2 {
		t.Fatalf("workspace ingress and egress selectors = %v", selectors)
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
}

func TestBucketServersReachOnlyDNSAndTelemetry(t *testing.T) {
	reconciler := &PlacementReconciler{Telemetry: testTelemetry()}
	service := labels.Set{labelApp: "resource-1"}
	bucket := labels.Set{labelApp: "resource-2", locolabels.LabelResourceType: resourceTypeBucket}
	egress := map[string]bool{}
	for _, policy := range reconciler.workspaceNetworkPolicies(testPlacement(), isolation.EgressExclusions{}) {
		if len(policy.Spec.Egress) == 0 {
			continue
		}
		raw, err := json.Marshal(policy.Spec.PodSelector)
		if err != nil {
			t.Fatal(err)
		}
		var podSelector metav1.LabelSelector
		if err = json.Unmarshal(raw, &podSelector); err != nil {
			t.Fatal(err)
		}
		selector, err := metav1.LabelSelectorAsSelector(&podSelector)
		if err != nil {
			t.Fatal(err)
		}
		if !selector.Matches(service) {
			t.Errorf("%s no longer applies to service pods", *policy.Name)
		}
		egress[*policy.Name] = selector.Matches(bucket)
	}
	want := map[string]bool{
		isolation.PolicyDNSEgress:      true,
		policyTelemetryEgress:          true,
		policyWorkspaceEgress:          false,
		policyGatewayEgress:            false,
		isolation.PolicyInternetEgress: false,
	}
	if !maps.Equal(egress, want) {
		t.Errorf("egress policies that let bucket servers out = %v, want %v", egress, want)
	}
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

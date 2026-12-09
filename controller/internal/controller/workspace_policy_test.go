package controller

import (
	"encoding/json"
	"maps"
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
		isolation.PolicyInternetEgress: false,
	}
	if !maps.Equal(egress, want) {
		t.Errorf("egress policies that let bucket servers out = %v, want %v", egress, want)
	}
}

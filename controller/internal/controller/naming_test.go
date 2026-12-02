package controller

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	testPlacementID              = "test-placement"
	testGateway                  = "test-gateway"
	testProductionEnvironmentID  = "019a6f3e-8c2b-7d41-9e5f-000000000003"
	testPreviewEnvironmentID     = "019a6f3e-8c2b-7d41-9e5f-000000000004"
	testWorkspaceNamespacePrefix = "loco-ws-"
)

func testAppName(app *locov1alpha1.Placement) string {
	return locov1alpha1.PlacementName(app.Spec.ResourceID)
}

func testEnvironmentNamespace(app *locov1alpha1.Placement) string {
	return app.Namespace
}

func ensureTestNamespace(ctx context.Context, kubeClient client.Client, app *locov1alpha1.Placement) error {
	r := &PlacementReconciler{
		Client:    kubeClient,
		APIReader: kubeClient,
	}
	return r.ensureNamespace(ctx, app)
}

func TestNamesFitKubernetesLimitsForRealIDs(t *testing.T) {
	app := &locov1alpha1.Placement{
		Namespace: testWorkspaceNamespacePrefix + testPreviewEnvironmentID,
		Spec: locov1alpha1.PlacementSpec{
			PlacementID:   testPlacementID,
			Disk:          testDisk,
			Type:          testAppType,
			ResourceID:    "019a6f3e-8c2b-7d41-9e5f-3b2a1c0d9e8f",
			WorkspaceID:   "019a6f3e-8c2b-7d41-9e5f-000000000005",
			EnvironmentID: testPreviewEnvironmentID,
		},
	}

	namespace := testEnvironmentNamespace(app)
	if errs := validation.IsDNS1123Label(namespace); len(errs) > 0 {
		t.Errorf("namespace %q is not a valid namespace name: %v", namespace, errs)
	}
	if errs := validation.IsValidLabelValue(namespace); len(errs) > 0 {
		t.Errorf("namespace %q is not a valid label value: %v", namespace, errs)
	}

	name := testAppName(app)
	if errs := validation.IsDNS1123Label(name); len(errs) > 0 {
		t.Errorf("name %q is not a valid service name: %v", name, errs)
	}
	envSecretName := locov1alpha1.PlacementEnvSecretName(&app.Spec, 1)
	routeName := getRouteName(app)
	for _, objectName := range []string{envSecretName, routeName} {
		if errs := validation.IsDNS1123Subdomain(objectName); len(errs) > 0 {
			t.Errorf("object name %q is invalid: %v", objectName, errs)
		}
	}
}

func testOwnerReferences(app *locov1alpha1.Placement) []metav1.OwnerReference {
	return []metav1.OwnerReference{*metav1.NewControllerRef(app, locov1alpha1.GroupVersion.WithKind("Placement"))}
}

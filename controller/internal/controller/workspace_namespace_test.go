package controller

import (
	"testing"

	"k8s.io/apimachinery/pkg/types"

	egv1a1 "github.com/envoyproxy/gateway/api/v1alpha1"

	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	v1Gateway "sigs.k8s.io/gateway-api/apis/v1"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

func workspaceTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatalf("install client-go scheme: %v", err)
	}
	if err := locov1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("install loco scheme: %v", err)
	}
	if err := v1Gateway.Install(scheme); err != nil {
		t.Fatalf("install gateway scheme: %v", err)
	}
	if err := egv1a1.AddToScheme(scheme); err != nil {
		t.Fatalf("install Envoy Gateway scheme: %v", err)
	}
	return scheme
}

func workspaceApp(name, resourceID string) *locov1alpha1.Placement {
	app := testPlacement()
	app.Name = locov1alpha1.PlacementName(resourceID)
	app.UID = types.UID(name)
	app.Spec.ResourceID = resourceID
	return app
}

func TestAppsInAWorkspaceShareANamespace(t *testing.T) {
	first := workspaceApp("first", "1")
	second := workspaceApp("second", "3")
	if testEnvironmentNamespace(first) != testEnvironmentNamespace(second) {
		t.Fatalf("namespaces differ: %q and %q", testEnvironmentNamespace(first), testEnvironmentNamespace(second))
	}
	if testAppName(first) == testAppName(second) {
		t.Fatalf("apps share the object name %q", testAppName(first))
	}
}

func TestEnvironmentsSeparateWorkloadsForTheSameResource(t *testing.T) {
	production := workspaceApp("production", "shared-resource")
	production.Spec.EnvironmentID = testProductionEnvironmentID
	production.Namespace = locov1alpha1.EnvironmentNamespace(
		testWorkspaceNamespacePrefix,
		production.Spec.EnvironmentID,
	)
	staging := production.DeepCopy()
	staging.Spec.EnvironmentID = testPreviewEnvironmentID
	staging.Namespace = locov1alpha1.EnvironmentNamespace(testWorkspaceNamespacePrefix, staging.Spec.EnvironmentID)
	if testEnvironmentNamespace(production) == testEnvironmentNamespace(staging) {
		t.Fatal("environments share a workload namespace")
	}
	if testAppName(production) != testAppName(staging) {
		t.Fatal("resource workload names differ across environment namespaces")
	}
}

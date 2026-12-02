package controller

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/types"

	egv1a1 "github.com/envoyproxy/gateway/api/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	v1Gateway "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/team-loco/loco/controller/internal/managed"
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

func objectExists(t *testing.T, kubeClient client.Client, obj client.Object) bool {
	t.Helper()
	key := client.ObjectKeyFromObject(obj)
	err := kubeClient.Get(context.Background(), key, obj)
	if apierrors.IsNotFound(err) {
		return false
	}
	if err != nil {
		t.Fatalf("get %T %s: %v", obj, key, err)
	}
	return true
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

func TestPlacementFinalizationPreservesSharedEnvironmentObjects(t *testing.T) {
	ctx := t.Context()
	app := workspaceApp("finalizing", "1")
	app.Finalizers = []string{locov1alpha1.FinalizerAppResourcesCleanup}
	namespace := &corev1.Namespace{Name: testEnvironmentNamespace(app), Labels: managed.Labels()}
	secret := &corev1.Secret{Name: workspacePullSecretName, Namespace: namespace.Name}
	policy := &networkingv1.NetworkPolicy{Name: "workspace-isolation", Namespace: namespace.Name}
	kube := fake.NewClientBuilder().
		WithScheme(workspaceTestScheme(t)).
		WithObjects(app, namespace, secret, policy).
		Build()
	if err := kube.Delete(ctx, app); err != nil {
		t.Fatal(err)
	}
	if err := kube.Get(ctx, client.ObjectKeyFromObject(app), app); err != nil {
		t.Fatal(err)
	}
	r := &PlacementReconciler{Client: kube, APIReader: kube, Gateway: testGateway}
	if _, err := r.handleDeletion(ctx, app); err != nil {
		t.Fatal(err)
	}
	if objectExists(t, kube, app) {
		t.Fatal("Placement did not finalize")
	}
	for _, object := range []client.Object{namespace, secret, policy} {
		if !objectExists(t, kube, object) {
			t.Fatalf("shared %T %s was removed", object, object.GetName())
		}
	}
}

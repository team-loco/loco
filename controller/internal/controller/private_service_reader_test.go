package controller

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/team-loco/loco/controller/internal/managed"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
)

// staleCache writes to the apiserver but reads a snapshot that never sees those writes.
type staleCache struct {
	client.Client
	snapshot client.Client
}

func (c staleCache) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	return c.snapshot.Get(ctx, key, obj, opts...)
}

func (c staleCache) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	return c.snapshot.List(ctx, list, opts...)
}

func TestPrivateServiceLifecycleConvergesFromAStaleCache(t *testing.T) {
	app := workspaceApp("app", "abc")
	app.UID = "app-uid"
	app.Spec.Slug = testPrivateHTTPName
	labels := map[string]string{
		locolabels.LabelManagedBy: locolabels.ControllerManagedBy,
		managed.LabelComponent:    componentPrivateService,
	}
	old := &corev1.Service{
		Name:            "old-cart",
		Namespace:       testEnvironmentNamespace(app),
		UID:             "old-alias-uid",
		Labels:          labels,
		OwnerReferences: testOwnerReferences(app),
	}
	scheme := workspaceTestScheme(t)
	live := fake.NewClientBuilder().WithScheme(scheme).WithObjects(old.DeepCopy()).Build()
	snapshot := fake.NewClientBuilder().WithScheme(scheme).WithObjects(old.DeepCopy()).Build()
	r := &PlacementReconciler{
		Client:    staleCache{Client: live, snapshot: snapshot},
		APIReader: live,
		Gateway:   testGateway,
	}
	// The second pass finds the Service it created missing from the cache and its old alias still there.
	for range 2 {
		if err := r.ensurePrivateService(context.Background(), app); err != nil {
			t.Fatal(err)
		}
	}
	key := client.ObjectKeyFromObject(old)
	if err := live.Get(context.Background(), key, &corev1.Service{}); !apierrors.IsNotFound(err) {
		t.Fatalf("old alias remains: %v", err)
	}
	key.Name = testPrivateHTTPName
	if err := live.Get(context.Background(), key, &corev1.Service{}); err != nil {
		t.Fatalf("private service missing: %v", err)
	}
	if err := r.prunePrivateServices(context.Background(), app, ""); err != nil {
		t.Fatal(err)
	}
	if err := live.Get(context.Background(), key, &corev1.Service{}); !apierrors.IsNotFound(err) {
		t.Fatalf("deleted alias remains: %v", err)
	}
}

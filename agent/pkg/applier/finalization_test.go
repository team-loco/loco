package applier

import (
	"context"
	"errors"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

func TestPlacementDeletionWaitsForApplicationFinalization(t *testing.T) {
	app := appliedApplication(1, true)
	app.Finalizers = []string{loco.FinalizerAppResourcesCleanup}
	a := newTestApplier(t, app)
	deletion := placement(t, testPlacementID, 2)
	if err := a.DeletePlacement(t.Context(), deletion); !apierrors.IsConflict(err) {
		t.Fatalf("delete before finalization = %v, want retryable conflict", err)
	}
	retiring, err := a.live(t)
	if err != nil {
		t.Fatal(err)
	}
	if retiring.DeletionTimestamp.IsZero() {
		t.Fatal("Placement deletion was not requested")
	}
	retiring.Finalizers = nil
	if err := a.client.Update(t.Context(), retiring); err != nil {
		t.Fatal(err)
	}
	if err := a.DeletePlacement(t.Context(), deletion); err != nil {
		t.Fatalf("delete after finalization = %v", err)
	}
	// Only the acknowledged retirement lets the API allocate another placement ID.
	replacement := placement(t, "replacement", 1)
	if err := a.ApplyPlacement(t.Context(), replacement); err != nil {
		t.Fatal(err)
	}
	if err := a.DeletePlacement(t.Context(), deletion); err != nil {
		t.Fatal(err)
	}
	current := &loco.Placement{}
	key := client.ObjectKey{Namespace: testNamespace, Name: loco.PlacementName(replacement.ResourceID)}
	if err := a.client.Get(t.Context(), key, current); err != nil {
		t.Fatalf("late deletion removed the replacement: %v", err)
	}
}

func TestReenabledPlacementWaitsBeforeUpdatingRetiringApplicationSecrets(t *testing.T) {
	app := appliedApplication(1, true)
	app.Finalizers = []string{loco.FinalizerAppResourcesCleanup}
	app.DeletionTimestamp = new(metav1.Now())
	a, writes := newRecordingApplier(t, app, stagedSecret(1, "old"))
	requested := placement(t, testPlacementID, 3)
	requested.Application = serviceApplication(t)
	requested.EnvSecret = &EnvSecret{Revision: 3, Data: map[string][]byte{databaseURLName: []byte("new")}}
	if err := a.ApplyPlacement(t.Context(), requested); !apierrors.IsConflict(err) {
		t.Fatalf("apply during finalization = %v, want retryable conflict", err)
	}
	if len(writes.writes) != 0 {
		t.Fatalf("apply during finalization wrote %v", writes.writes)
	}
	secret, err := a.envSecret(t)
	if err != nil || string(secret.Data[databaseURLName]) != "old" {
		t.Fatalf("retiring placement's staged Secret changed: %v", err)
	}
	app.Finalizers = nil
	if err = a.client.Update(t.Context(), app); err != nil {
		t.Fatal(err)
	}
	// Real Kubernetes garbage-collects the staged Secret with its Placement.
	if err = a.client.Delete(t.Context(), &corev1.Secret{Name: secret.Name, Namespace: secret.Namespace}); err != nil {
		t.Fatal(err)
	}
	if err = a.ApplyPlacement(t.Context(), requested); err != nil {
		t.Fatalf("apply after finalization = %v", err)
	}
	secret, err = a.envSecret(t)
	if err != nil || string(secret.Data[databaseURLName]) != "new" {
		t.Fatalf("reenabled placement's staged Secret missing: %v", err)
	}
	if err := a.DeletePlacement(t.Context(), placement(t, testPlacementID, 2)); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("late old delete = %v, want stale revision", err)
	}
}

func TestDeletePlacementKeepsAReplacementCreatedAfterItsRead(t *testing.T) {
	const replacementID = "replacement"
	app := appliedApplication(1, false)
	app.ResourceVersion = "1"
	a := newTestApplier(t, app)
	base, ok := a.client.(client.WithWatch)
	if !ok {
		t.Fatal("fake client cannot watch")
	}
	replaced := false
	a.client = interceptor.NewClient(
		base,
		interceptor.Funcs{
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				if !replaced {
					replaced = true
					if err := c.Delete(ctx, obj); err != nil {
						return err
					}
					replacement := app.DeepCopy()
					replacement.UID = replacementID
					replacement.ResourceVersion = ""
					replacement.Spec.PlacementID = replacementID
					if err := c.Create(ctx, replacement); err != nil {
						return err
					}
				}
				options := &client.DeleteOptions{}
				for _, option := range opts {
					option.ApplyToDelete(options)
				}
				if options.PropagationPolicy == nil ||
					*options.PropagationPolicy != metav1.DeletePropagationForeground {
					t.Fatal("placement deletion must wait for foreground garbage collection")
				}
				if options.Preconditions == nil || options.Preconditions.UID == nil ||
					options.Preconditions.ResourceVersion == nil {
					t.Fatal("placement delete omitted UID or resourceVersion preconditions")
				}
				if *options.Preconditions.UID != obj.GetUID() ||
					*options.Preconditions.ResourceVersion != obj.GetResourceVersion() {
					t.Fatal("placement delete preconditions differ from its read")
				}
				return apierrors.NewConflict(
					loco.GroupVersion.WithResource("placements").GroupResource(),
					obj.GetName(),
					errors.New("UID precondition failed"),
				)
			},
		},
	)
	if err := a.DeletePlacement(t.Context(), placement(t, testPlacementID, 2)); err != nil {
		t.Fatal(err)
	}
	current, err := a.live(t)
	if err != nil {
		t.Fatal(err)
	}
	if current.UID != replacementID {
		t.Fatalf("replacement UID = %s", current.UID)
	}
}

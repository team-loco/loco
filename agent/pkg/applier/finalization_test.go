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
	app.Finalizers = []string{metav1.FinalizerDeleteDependents}
	a := newTestApplier(t, app, stagedSecret(1, "held"))
	deletion := placement(t, testPlacementID, 2)
	if err := a.DeletePlacement(t.Context(), deletion); !errors.Is(err, ErrPlacementDeleting) {
		t.Fatalf("delete before finalization = %v, want cleanup pending", err)
	}
	if _, err := a.envSecret(t); err != nil {
		t.Fatalf("staged Secret removed before finalization: %v", err)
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
	var source corev1.Secret
	sourceKey := client.ObjectKey{Namespace: testAgentNamespace, Name: loco.StagedEnvSecretName(testPlacementID)}
	if err := a.client.Get(t.Context(), sourceKey, &source); !apierrors.IsNotFound(err) {
		t.Fatalf("staged Secret after finalization = %v", err)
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
	app.Finalizers = []string{metav1.FinalizerDeleteDependents}
	app.DeletionTimestamp = new(metav1.Now())
	a, writes := newRecordingApplier(t, app, stagedSecret(1, "old"))
	requested := placement(t, testPlacementID, 3)
	requested.Application = serviceApplication(t)
	requested.EnvSecret = &EnvSecret{Revision: 3, Data: map[string][]byte{databaseURLName: []byte("new")}}
	if err := a.ApplyPlacement(t.Context(), requested); !errors.Is(err, ErrPlacementDeleting) {
		t.Fatalf("apply during finalization = %v, want cleanup pending", err)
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

func placedVolume() *loco.Placement {
	volume := appliedApplication(1, false)
	volume.Spec.Type, volume.Spec.ServiceSpec = loco.ResourceTypeVolume, nil
	volume.Spec.VolumeSpec = &loco.VolumeSpec{}
	volume.Finalizers = []string{loco.FinalizerVolumeBackups}
	return volume
}

func TestADeletedVolumeIsMarkedBeforeItsDeletion(t *testing.T) {
	a := newTestApplier(t, placedVolume())
	base, ok := a.client.(client.WithWatch)
	if !ok {
		t.Fatal("fake client cannot watch")
	}
	errStopped := errors.New("the agent stopped")
	a.client = interceptor.NewClient(base, interceptor.Funcs{
		Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
			return errStopped
		},
	})
	deletion := placement(t, testPlacementID, 2)
	if err := a.DeletePlacement(t.Context(), deletion); !errors.Is(err, errStopped) {
		t.Fatalf("delete = %v, want it stopped", err)
	}
	volume, err := a.live(t)
	if err != nil {
		t.Fatal(err)
	}
	if !volume.DeletionTimestamp.IsZero() || !volume.DeletedForGood() {
		t.Fatalf("volume after the stop = %+v, want it marked and not deleted", volume.ObjectMeta)
	}

	a.client = base
	if err = a.DeletePlacement(t.Context(), deletion); !errors.Is(err, ErrPlacementDeleting) {
		t.Fatalf("delete after the stop = %v, want cleanup pending", err)
	}
	if volume, err = a.live(t); err != nil {
		t.Fatal(err)
	}
	if volume.DeletionTimestamp.IsZero() || !volume.DeletedForGood() {
		t.Fatalf("volume after the deletion = %+v, want it marked and deleted", volume.ObjectMeta)
	}
}

func TestAVolumeWantedAgainIsNotDeletedForGood(t *testing.T) {
	marked := placedVolume()
	marked.Annotations[loco.KeyDeletedRevision] = "2"
	a := newTestApplier(t, marked)
	if err := a.ApplyPlacement(t.Context(), placement(t, testPlacementID, 3)); err != nil {
		t.Fatal(err)
	}
	volume, err := a.live(t)
	if err != nil {
		t.Fatal(err)
	}
	if volume.DeletedForGood() {
		t.Fatalf("annotations = %v, want the deletion undone", volume.Annotations)
	}
}

func TestAVolumeThatIsAlreadyBeingDeletedIsMarked(t *testing.T) {
	deleting := placedVolume()
	deleting.DeletionTimestamp = new(metav1.Now())
	a := newTestApplier(t, deleting)
	if err := a.DeletePlacement(t.Context(), placement(t, testPlacementID, 2)); !errors.Is(err, ErrPlacementDeleting) {
		t.Fatalf("delete = %v, want cleanup pending", err)
	}
	volume, err := a.live(t)
	if err != nil {
		t.Fatal(err)
	}
	if !volume.DeletedForGood() {
		t.Fatalf("annotations = %v, want the volume marked", volume.Annotations)
	}
}

func TestDeletingPlacementIsReadOnce(t *testing.T) {
	app := appliedApplication(1, true)
	app.Finalizers = []string{metav1.FinalizerDeleteDependents}
	app.DeletionTimestamp = new(metav1.Now())
	a := newTestApplier(t, app)
	base, ok := a.client.(client.WithWatch)
	if !ok {
		t.Fatal("fake client cannot watch")
	}
	reads := 0
	a.client = interceptor.NewClient(base, interceptor.Funcs{
		Get: func(
			ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption,
		) error {
			if _, placement := obj.(*loco.Placement); placement {
				reads++
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	err := a.DeletePlacement(t.Context(), placement(t, testPlacementID, 2))
	if !errors.Is(err, ErrPlacementDeleting) || apierrors.IsConflict(err) {
		t.Fatalf("deleting state = %v", err)
	}
	if reads != 1 {
		t.Fatalf("deleting Placement reads = %d, want one", reads)
	}
}

func TestAKeptVolumeBlocksANewPlacementOfItsResourceUntilItIsDeleted(t *testing.T) {
	requested := placement(t, "restored", 1)
	kept := appliedApplication(1, false)
	kept.Spec.PlacementID = "kept"
	kept.Annotations[loco.KeyPlacementID] = "kept"
	kept.Spec.Type = loco.ResourceTypeVolume
	a, writes := newRecordingApplier(t, kept)
	if err := a.ApplyPlacement(t.Context(), requested); !errors.Is(err, ErrPlacementKept) {
		t.Fatalf("apply over a kept volume = %v, want it blocked", err)
	}
	if len(writes.writes) != 0 {
		t.Fatalf("apply over a kept volume wrote %v", writes.writes)
	}
	if err := a.client.Delete(t.Context(), kept); err != nil {
		t.Fatal(err)
	}
	if err := a.ApplyPlacement(t.Context(), requested); err != nil {
		t.Fatalf("apply after the operator deleted the kept volume = %v", err)
	}
}

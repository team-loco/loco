package applier

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	keptEnvironment  = "kept"
	keptWorkspace    = "kept-id"
	droppedWorkspace = "dropped-id"
	// orphanedEnvironment holds orphan Placements and has no namespace.
	orphanedEnvironment = "orphaned"
)

func TestKeepWorkspacesDeletesOrphanPlacementsAndDroppedNamespaces(t *testing.T) {
	ctx := t.Context()
	kept := workspaceNamespace(keptEnvironment, keptWorkspace)
	dropped := workspaceNamespace("dropped", droppedWorkspace)
	droppedSibling := workspaceNamespace("dropped-second-environment", droppedWorkspace)
	unmanaged := workspaceNamespace("unmanaged", droppedWorkspace)
	delete(unmanaged.Labels, locolabels.LabelManagedBy)
	// The spec, not the label, names the workspace a Placement belongs to.
	droppedApp := workspaceApplication("dropped", keptWorkspace, droppedWorkspace, true)
	keptApp := workspaceApplication(keptEnvironment, droppedWorkspace, keptWorkspace, true)
	orphan := workspaceApplication("orphan", "orphan-id", "orphan-id", true)
	a := newTestApplier(t, kept, dropped, droppedSibling, unmanaged, droppedApp, keptApp, orphan)
	base, ok := a.client.(client.WithWatch)
	if !ok {
		t.Fatal("fake client cannot watch")
	}
	a.client = interceptor.NewClient(base, interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, placed := obj.(*locov1alpha1.Placement); placed {
				options := (&client.DeleteOptions{}).ApplyOptions(opts)
				if options.PropagationPolicy == nil ||
					*options.PropagationPolicy != metav1.DeletePropagationForeground {
					t.Fatal("orphan Placement deletion must use foreground garbage collection")
				}
				pre := options.Preconditions
				if pre == nil {
					t.Fatal("orphan Placement deletion lacks preconditions")
				}
				if pre.UID == nil || pre.ResourceVersion == nil {
					t.Fatal("orphan Placement deletion lacks UID or resourceVersion preconditions")
				}
				if *pre.UID != obj.GetUID() || *pre.ResourceVersion != obj.GetResourceVersion() {
					t.Fatal("orphan Placement delete preconditions differ from the listed Placement")
				}
			}
			return c.Delete(ctx, obj, opts...)
		},
	})

	// The first call deletes the Placements, the second the namespaces they no longer hold.
	for range 2 {
		if err := a.KeepWorkspaces(ctx, &agentv1.KeepWorkspaces{Environments: []*agentv1.KeepWorkspaces_Environment{{
			WorkspaceId: keptWorkspace, EnvironmentId: keptEnvironment,
		}}, OrphanPlacementIds: []string{droppedApp.Name, orphan.Name}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, app := range []*locov1alpha1.Placement{droppedApp, orphan} {
		if exists(t, a, app) {
			t.Errorf("Placement %s of a dropped workspace remains", app.Name)
		}
	}
	if !exists(t, a, keptApp) {
		t.Error("the kept workspace's Placement was deleted")
	}
	for _, ns := range []*corev1.Namespace{dropped, droppedSibling} {
		if exists(t, a, ns) {
			t.Errorf("namespace %s of the dropped workspace remains", ns.Name)
		}
	}
	for _, ns := range []*corev1.Namespace{kept, unmanaged} {
		if !exists(t, a, ns) {
			t.Errorf("namespace %s was deleted", ns.Name)
		}
	}
}

func TestKeepWorkspacesDeletesABucketOnlyWhenTheControlPlaneDeletedIt(t *testing.T) {
	namespace := workspaceNamespace("bucket", droppedWorkspace)
	bucket := workspaceApplication("bucket", droppedWorkspace, droppedWorkspace, true)
	bucket.Spec.Type = locov1alpha1.ResourceTypeBucket
	service := workspaceApplication("service", droppedWorkspace, droppedWorkspace, true)
	service.Spec.Type = locov1alpha1.ResourceTypeService
	a := newTestApplier(t, namespace, bucket, service)
	if err := a.KeepWorkspaces(
		t.Context(), &agentv1.KeepWorkspaces{OrphanPlacementIds: []string{bucket.Name, service.Name}},
	); err != nil {
		t.Fatal(err)
	}
	if !exists(t, a, bucket) || !exists(t, a, namespace) {
		t.Error("an orphan bucket or its namespace was deleted")
	}
	if exists(t, a, service) {
		t.Error("the orphan service remains")
	}
	if err := a.KeepWorkspaces(
		t.Context(), &agentv1.KeepWorkspaces{FailedDeletePlacementIds: []string{bucket.Name}},
	); err != nil {
		t.Fatal(err)
	}
	if exists(t, a, bucket) {
		t.Error("a bucket the control plane deleted remains")
	}
}

func TestKeepWorkspacesMarksAVolumeTheControlPlaneDeleted(t *testing.T) {
	a := newTestApplier(t, placedVolume())
	if err := a.KeepWorkspaces(
		t.Context(), &agentv1.KeepWorkspaces{FailedDeletePlacementIds: []string{testPlacementID}},
	); err != nil {
		t.Fatal(err)
	}
	volume, err := a.live(t)
	if err != nil {
		t.Fatal(err)
	}
	if volume.DeletionTimestamp.IsZero() || !volume.DeletedForGood() {
		t.Fatalf("volume = %+v, want it marked and deleted", volume.ObjectMeta)
	}
}

func TestKeepWorkspacesDeletesANamespaceOnlyAfterItsOrphanPlacements(t *testing.T) {
	ctx := t.Context()
	namespace := workspaceNamespace("dropped", droppedWorkspace)
	placed := workspaceApplication("dropped", droppedWorkspace, droppedWorkspace, true)
	placed.Finalizers = []string{metav1.FinalizerDeleteDependents}
	unplaced := workspaceApplication("dropped", droppedWorkspace, droppedWorkspace, false)
	a := newTestApplier(t, namespace, placed)

	if err := a.KeepWorkspaces(ctx, &agentv1.KeepWorkspaces{OrphanPlacementIds: []string{placed.Name}}); err != nil {
		t.Fatal(err)
	}
	if !exists(t, a, namespace) {
		t.Fatal("namespace deleted while a terminating Placement of its workspace remains")
	}

	if err := a.client.Get(ctx, client.ObjectKeyFromObject(placed), placed); err != nil {
		t.Fatal(err)
	}
	if placed.DeletionTimestamp.IsZero() {
		t.Fatal("the placed Placement of a dropped workspace is not deleting")
	}
	placed.Finalizers = nil
	if err := a.client.Update(ctx, placed); err != nil {
		t.Fatal(err)
	}
	if err := a.client.Create(ctx, unplaced); err != nil {
		t.Fatal(err)
	}
	if err := a.KeepWorkspaces(ctx, &agentv1.KeepWorkspaces{OrphanPlacementIds: []string{placed.Name}}); err != nil {
		t.Fatal(err)
	}
	if !exists(t, a, unplaced) {
		t.Fatal("a Placement without placement annotations was deleted")
	}
	if !exists(t, a, namespace) {
		t.Fatal("namespace deleted while an unplaced Placement of its workspace remains")
	}

	if err := a.client.Delete(ctx, unplaced); err != nil {
		t.Fatal(err)
	}
	if err := a.KeepWorkspaces(ctx, &agentv1.KeepWorkspaces{OrphanPlacementIds: []string{placed.Name}}); err != nil {
		t.Fatal(err)
	}
	if exists(t, a, namespace) {
		t.Fatal("namespace remains after its workspace's Placements are gone")
	}
}

func workspaceNamespace(name, workspaceID string) *corev1.Namespace {
	return &corev1.Namespace{Name: name, Labels: map[string]string{
		locolabels.LabelManagedBy: locolabels.ControllerManagedBy,
		locolabels.LabelLocoApp:   "true", locolabels.LabelWorkspaceID: workspaceID,
		locolabels.LabelEnvironmentID: name,
	}}
}

func workspaceApplication(name, label, workspaceID string, placed bool) *locov1alpha1.Placement {
	app := &locov1alpha1.Placement{Name: name, Namespace: testNamespace,
		Labels: map[string]string{locolabels.LabelWorkspaceID: label},
		Spec:   locov1alpha1.PlacementSpec{WorkspaceID: workspaceID, EnvironmentID: name},
	}
	if placed {
		app.Spec.PlacementID = name
		app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "1"}
	}
	return app
}

func exists(t *testing.T, a *Applier, obj client.Object) bool {
	t.Helper()
	live, ok := obj.DeepCopyObject().(client.Object)
	if !ok {
		t.Fatalf("%T is not a client.Object", obj)
	}
	err := a.client.Get(t.Context(), client.ObjectKeyFromObject(obj), live)
	if apierrors.IsNotFound(err) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return true
}

func TestKeepWorkspacesPrunesOneEnvironmentAfterItsOrphanFinalizers(t *testing.T) {
	ctx := t.Context()
	kept := workspaceNamespace(keptEnvironment, keptWorkspace)
	dropped := workspaceNamespace("dropped", keptWorkspace)
	placed := workspaceApplication("dropped", droppedWorkspace, keptWorkspace, true)
	placed.Finalizers = []string{metav1.FinalizerDeleteDependents}
	keptApp := workspaceApplication(keptEnvironment, keptWorkspace, keptWorkspace, true)
	a := newTestApplier(t, kept, dropped, placed, keptApp)
	keep := []*agentv1.KeepWorkspaces_Environment{{WorkspaceId: keptWorkspace, EnvironmentId: keptEnvironment}}
	for range 2 {
		if err := a.KeepWorkspaces(
			ctx, &agentv1.KeepWorkspaces{Environments: keep, OrphanPlacementIds: []string{placed.Name}},
		); err != nil {
			t.Fatal(err)
		}
		if !exists(t, a, dropped) {
			t.Fatal("environment namespace deleted before its Placement finalizer completed")
		}
	}
	if err := a.client.Get(ctx, client.ObjectKeyFromObject(placed), placed); err != nil {
		t.Fatal(err)
	}
	if placed.DeletionTimestamp.IsZero() {
		t.Fatal("Placement of the dropped environment is not deleting")
	}
	placed.Finalizers = nil
	if err := a.client.Update(ctx, placed); err != nil {
		t.Fatal(err)
	}
	if err := a.KeepWorkspaces(
		ctx, &agentv1.KeepWorkspaces{Environments: keep, OrphanPlacementIds: []string{placed.Name}},
	); err != nil {
		t.Fatal(err)
	}
	if exists(t, a, dropped) {
		t.Fatal("environment namespace remains after its Placement is gone")
	}
	if !exists(t, a, kept) || !exists(t, a, keptApp) {
		t.Fatal("the sibling environment was deleted")
	}
	t.Log("dropped environment waits for its Placement finalizer, then is pruned; sibling environment remains")
}

func TestKeepWorkspacesUsesNamespaceDeletePreconditions(t *testing.T) {
	ctx := t.Context()
	ns := workspaceNamespace("dropped", keptWorkspace)
	ns.UID = "namespace-uid"
	a := newTestApplier(t, ns)
	deleted := false
	c, ok := a.client.(client.WithWatch)
	if !ok {
		t.Fatal("fake client does not support watch")
	}
	a.client = interceptor.NewClient(c, interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			options := (&client.DeleteOptions{}).ApplyOptions(opts)
			pre := options.Preconditions
			if pre == nil {
				t.Fatal("namespace deletion lacks preconditions")
			}
			if pre.UID == nil || pre.ResourceVersion == nil {
				t.Fatal("namespace deletion lacks UID or resourceVersion preconditions")
			}
			if *pre.UID != obj.GetUID() || *pre.ResourceVersion != obj.GetResourceVersion() {
				t.Fatal("namespace deletion preconditions differ from the listed namespace")
			}
			deleted = true
			return c.Delete(ctx, obj, opts...)
		},
	})
	if err := a.KeepWorkspaces(ctx, &agentv1.KeepWorkspaces{Environments: []*agentv1.KeepWorkspaces_Environment{{
		WorkspaceId: keptWorkspace, EnvironmentId: keptEnvironment,
	}}}); err != nil {
		t.Fatal(err)
	}
	if !deleted {
		t.Fatal("dropped environment namespace was not deleted")
	}
}

func TestKeepWorkspacesWaitsForPlacementDeletion(t *testing.T) {
	ctx := t.Context()
	namespace := workspaceNamespace("dropped", droppedWorkspace)
	app := workspaceApplication("dropped", droppedWorkspace, droppedWorkspace, true)
	app.Namespace = testNamespacePrefix + "dropped"
	app.Name = locov1alpha1.PlacementName("dropped")
	app.Finalizers = []string{metav1.FinalizerDeleteDependents}
	a := newTestApplier(t, namespace, app)
	if err := a.KeepWorkspaces(ctx, &agentv1.KeepWorkspaces{}); err != nil {
		t.Fatal(err)
	}
	if err := a.client.Get(ctx, client.ObjectKeyFromObject(app), app); err != nil {
		t.Fatal(err)
	}
	if !app.DeletionTimestamp.IsZero() {
		t.Fatal("namespace pruning started deletion of a known placement")
	}
	if !exists(t, a, namespace) {
		t.Fatal("namespace deleted while its placement remains")
	}
	deletion := Placement{
		ID:            app.Spec.PlacementID,
		ResourceID:    "dropped",
		EnvironmentID: app.Spec.EnvironmentID,
		Revision:      2,
	}
	if err := a.DeletePlacement(ctx, deletion); !errors.Is(err, ErrPlacementDeleting) {
		t.Fatalf("placement deletion = %v, want cleanup pending", err)
	}
	if err := a.KeepWorkspaces(ctx, &agentv1.KeepWorkspaces{}); err != nil {
		t.Fatal(err)
	}
	if !exists(t, a, namespace) {
		t.Fatal("namespace deleted before placement cleanup finished")
	}
	if err := a.client.Get(ctx, client.ObjectKeyFromObject(app), app); err != nil {
		t.Fatal(err)
	}
	app.Finalizers = nil
	if err := a.client.Update(ctx, app); err != nil {
		t.Fatal(err)
	}
	if err := a.DeletePlacement(ctx, deletion); err != nil {
		t.Fatalf("placement deletion after cleanup = %v", err)
	}
	if err := a.KeepWorkspaces(ctx, &agentv1.KeepWorkspaces{}); err != nil {
		t.Fatal(err)
	}
	if exists(t, a, namespace) {
		t.Fatal("namespace remains after placement cleanup")
	}
	t.Log(
		"prune preserves known Placement; placement deletion waits for finalizer; namespace is removed after cleanup",
	)
}

func TestKeepWorkspacesDeletesAnOrphanInAKeptEnvironment(t *testing.T) {
	namespace := workspaceNamespace(keptEnvironment, keptWorkspace)
	app := workspaceApplication("orphan", keptWorkspace, keptWorkspace, true)
	app.Spec.EnvironmentID = keptEnvironment
	a := newTestApplier(t, namespace, app)
	if err := a.KeepWorkspaces(
		t.Context(),
		&agentv1.KeepWorkspaces{Environments: []*agentv1.KeepWorkspaces_Environment{{
			WorkspaceId: keptWorkspace, EnvironmentId: keptEnvironment,
		}}, OrphanPlacementIds: []string{app.Name}},
	); err != nil {
		t.Fatal(err)
	}
	if exists(t, a, app) || !exists(t, a, namespace) {
		t.Fatal("orphan cleanup must remove its Placement and preserve the kept namespace")
	}
}

func TestKeepWorkspacesDeletesTheOtherNamespacesWhenOneIsRefused(t *testing.T) {
	refused := workspaceNamespace("refused", droppedWorkspace)
	dropped := workspaceNamespace("dropped", droppedWorkspace)
	a := newTestApplier(t, refused, dropped)
	base, ok := a.client.(client.WithWatch)
	if !ok {
		t.Fatal("fake client cannot watch")
	}
	errRefused := errors.New("denied by an admission webhook")
	a.client = interceptor.NewClient(base, interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if obj.GetName() == refused.Name {
				return errRefused
			}
			return c.Delete(ctx, obj, opts...)
		},
	})
	if err := a.KeepWorkspaces(t.Context(), &agentv1.KeepWorkspaces{}); !errors.Is(err, errRefused) {
		t.Fatalf("KeepWorkspaces = %v, want the refusal", err)
	}
	if exists(t, a, dropped) {
		t.Fatal("a refused namespace delete stopped the next namespace's delete")
	}
}

func TestKeepWorkspacesKeepsTheNamespaceOfAnApplyInProgress(t *testing.T) {
	a := newTestApplier(t)
	base, ok := a.client.(client.WithWatch)
	if !ok {
		t.Fatal("fake client cannot watch")
	}
	namespaceCreated := make(chan struct{})
	pruned := make(chan struct{})
	a.client = interceptor.NewClient(base, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if err := c.Create(ctx, obj, opts...); err != nil {
				return err
			}
			if _, isNamespace := obj.(*corev1.Namespace); isNamespace {
				// The apply pauses between its namespace and its Placement while a prune may run.
				close(namespaceCreated)
				select {
				case <-pruned:
				case <-time.After(200 * time.Millisecond):
				}
			}
			return nil
		},
	})
	applied := make(chan error, 1)
	go func() { applied <- a.ApplyPlacement(context.Background(), placement(t, "new", 1)) }()
	<-namespaceCreated
	pruneErr := a.KeepWorkspaces(t.Context(), &agentv1.KeepWorkspaces{})
	close(pruned)
	if pruneErr != nil {
		t.Fatal(pruneErr)
	}
	if err := <-applied; err != nil {
		t.Fatal(err)
	}
	ns := &corev1.Namespace{}
	if err := base.Get(t.Context(), client.ObjectKey{Name: testNamespace}, ns); err != nil {
		t.Fatal(err)
	}
	if !ns.DeletionTimestamp.IsZero() {
		t.Fatal("the prune deleted the namespace of an apply in progress")
	}
}

func TestKeepWorkspacesDeletesAtMostTheLimitPerPass(t *testing.T) {
	ctx := t.Context()
	objects := make([]client.Object, 0, 2*(maxPruneDeletes+1))
	orphanIDs := make([]string, 0, maxPruneDeletes+1)
	for i := range maxPruneDeletes + 1 {
		orphan := workspaceApplication("orphan-"+strconv.Itoa(i), droppedWorkspace, droppedWorkspace, true)
		orphan.Spec.EnvironmentID = orphanedEnvironment
		objects = append(objects, orphan, workspaceNamespace("dropped-"+strconv.Itoa(i), droppedWorkspace))
		orphanIDs = append(orphanIDs, orphan.Name)
	}
	a := newTestApplier(t, objects...)
	count := func() (int, int) {
		t.Helper()
		var apps locov1alpha1.PlacementList
		var namespaces corev1.NamespaceList
		if err := a.client.List(ctx, &apps); err != nil {
			t.Fatal(err)
		}
		if err := a.client.List(ctx, &namespaces); err != nil {
			t.Fatal(err)
		}
		return len(apps.Items), len(namespaces.Items)
	}
	if err := a.KeepWorkspaces(ctx, &agentv1.KeepWorkspaces{OrphanPlacementIds: orphanIDs}); err != nil {
		t.Fatal(err)
	}
	if apps, namespaces := count(); apps != 1 || namespaces != 1 {
		t.Fatalf("after one pass %d Placements and %d namespaces remain, want 1 of each", apps, namespaces)
	}
	if err := a.KeepWorkspaces(ctx, &agentv1.KeepWorkspaces{OrphanPlacementIds: orphanIDs}); err != nil {
		t.Fatal(err)
	}
	if apps, namespaces := count(); apps != 0 || namespaces != 0 {
		t.Fatalf("after two passes %d Placements and %d namespaces remain, want none", apps, namespaces)
	}
	t.Logf("%d orphans and %d namespaces: %d of each per pass", maxPruneDeletes+1, maxPruneDeletes+1, maxPruneDeletes)
}

func TestKeepWorkspacesLimitCountsOnlyDeletesItStarts(t *testing.T) {
	ctx := t.Context()
	terminating := metav1.Now()
	objects := make([]client.Object, 0, 3*maxPruneDeletes+2)
	orphanIDs := make([]string, 0, maxPruneDeletes+1)
	for i := range maxPruneDeletes {
		stuck := workspaceApplication("stuck-"+strconv.Itoa(i), droppedWorkspace, droppedWorkspace, true)
		stuck.Spec.EnvironmentID = orphanedEnvironment
		stuck.DeletionTimestamp = &terminating
		stuck.Finalizers = []string{metav1.FinalizerDeleteDependents}
		stuckNamespace := workspaceNamespace("stuck-"+strconv.Itoa(i), droppedWorkspace)
		stuckNamespace.DeletionTimestamp = &terminating
		stuckNamespace.Finalizers = []string{"kubernetes"}
		refused := workspaceNamespace("refused-"+strconv.Itoa(i), droppedWorkspace)
		objects = append(objects, stuck, stuckNamespace, refused)
		orphanIDs = append(orphanIDs, stuck.Name)
	}
	orphan := workspaceApplication("orphan", droppedWorkspace, droppedWorkspace, true)
	orphan.Spec.EnvironmentID = orphanedEnvironment
	dropped := workspaceNamespace("dropped", droppedWorkspace)
	objects = append(objects, orphan, dropped)
	orphanIDs = append(orphanIDs, orphan.Name)
	a := newTestApplier(t, objects...)
	base, ok := a.client.(client.WithWatch)
	if !ok {
		t.Fatal("fake client cannot watch")
	}
	errRefused := errors.New("denied by an admission webhook")
	a.client = interceptor.NewClient(base, interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if strings.HasPrefix(obj.GetName(), "refused-") {
				return errRefused
			}
			return c.Delete(ctx, obj, opts...)
		},
	})
	err := a.KeepWorkspaces(ctx, &agentv1.KeepWorkspaces{OrphanPlacementIds: orphanIDs})
	if !errors.Is(err, errRefused) {
		t.Fatalf("KeepWorkspaces = %v, want the refusals", err)
	}
	if exists(t, a, orphan) || exists(t, a, dropped) {
		t.Fatal("terminating objects and refused deletes used up the prune limit")
	}
}

func TestKeepWorkspacesReadsPlacementsFromTheGivenReader(t *testing.T) {
	orphan := workspaceApplication("orphan", droppedWorkspace, droppedWorkspace, true)
	namespace := workspaceNamespace("orphan", droppedWorkspace)
	a := newTestApplier(t, namespace, orphan)
	placements := a.client
	base, ok := a.client.(client.WithWatch)
	if !ok {
		t.Fatal("fake client cannot watch")
	}
	a.client = interceptor.NewClient(base, interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, listsPlacements := list.(*locov1alpha1.PlacementList); listsPlacements {
				t.Error("KeepWorkspaces listed Placements from the API server")
			}
			return c.List(ctx, list, opts...)
		},
	})
	a.placements = placements
	if err := a.KeepWorkspaces(
		t.Context(),
		&agentv1.KeepWorkspaces{OrphanPlacementIds: []string{orphan.Name}},
	); err != nil {
		t.Fatal(err)
	}
	if exists(t, a, orphan) {
		t.Fatal("the orphan the reader lists was not deleted")
	}
	if !exists(t, a, namespace) {
		t.Fatal("namespace deleted while the reader listed its Placement")
	}
}

func TestKeepWorkspacesKeepsWhatALiveListShowsTheCacheMissed(t *testing.T) {
	namespace := workspaceNamespace("fresh", droppedWorkspace)
	fresh := workspaceApplication("fresh", droppedWorkspace, droppedWorkspace, true)
	fresh.Spec.Type = locov1alpha1.ResourceTypeService
	fresh.Spec.ServiceSpec = &locov1alpha1.ServiceSpec{Deployment: &locov1alpha1.ServiceDeploymentSpec{
		EnvSecretRef: &locov1alpha1.EnvSecretRef{Name: "fresh-env", Revision: 1},
	}}
	staged := &corev1.Secret{Name: "fresh-env", Namespace: testAgentNamespace,
		Labels: map[string]string{locov1alpha1.KeyPlacementID: fresh.Name}}
	a := newTestApplier(t, namespace, fresh, staged)
	a.placements = newTestApplier(t).client
	if err := a.KeepWorkspaces(t.Context(), &agentv1.KeepWorkspaces{}); err != nil {
		t.Fatal(err)
	}
	if !exists(t, a, staged) || !exists(t, a, namespace) {
		t.Fatal("a Placement missing from the cache lost its staged Secret or namespace")
	}
}

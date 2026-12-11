package applier

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// KeepWorkspaces deletes orphan Placements, staged env Secrets no Placement references, and the
// namespaces of dropped environments after their Placements finish deleting. A delete that fails
// does not stop the others; the errors are joined.
func (a *Applier) KeepWorkspaces(
	ctx context.Context,
	kept []*agentv1.KeepWorkspaces_Environment,
	orphanIDs []string,
) error {
	a.pruning.Lock()
	defer a.pruning.Unlock()
	// Read sources first so a newly staged Secret follows its Placement in the snapshot.
	var secrets corev1.SecretList
	if err := a.client.List(
		ctx,
		&secrets,
		client.InNamespace(a.namespace),
		client.HasLabels{locov1alpha1.KeyPlacementID},
	); err != nil {
		return fmt.Errorf("list staged env Secrets: %w", err)
	}
	namespaces := &corev1.NamespaceList{}
	selector := client.MatchingLabels{
		locolabels.LabelManagedBy: locolabels.ControllerManagedBy,
		locolabels.LabelLocoApp:   "true",
	}
	if err := a.client.List(ctx, namespaces, selector, client.HasLabels{locolabels.LabelWorkspaceID}); err != nil {
		return fmt.Errorf("list workspace namespaces: %w", err)
	}
	cached := &locov1alpha1.PlacementList{}
	if err := a.placements.List(ctx, cached); err != nil {
		return fmt.Errorf("list Placements for workspace teardown: %w", err)
	}
	errs := a.deleteOrphanPlacements(ctx, cached.Items, orphanIDs)
	unreferenced := unreferencedSecrets(secrets.Items, cached.Items)
	dropped := droppedNamespaces(namespaces.Items, kept, cached.Items)
	if len(unreferenced) > 0 || len(dropped) > 0 {
		// The cache can miss a Placement written moments ago; the live list confirms what it needs.
		live := &locov1alpha1.PlacementList{}
		if err := a.client.List(ctx, live); err != nil {
			return errors.Join(append(errs, fmt.Errorf("list Placements to confirm teardown: %w", err))...)
		}
		unreferenced = unreferencedSecrets(unreferenced, live.Items)
		dropped = droppedNamespaces(dropped, kept, live.Items)
	}
	for i := range unreferenced {
		if err := a.deleteEnvSecret(ctx, &unreferenced[i]); err != nil {
			errs = append(errs, err)
		}
	}
	errs = append(errs, a.deleteNamespaces(ctx, dropped)...)
	return errors.Join(errs...)
}

// maxPruneDeletes caps the orphan Placements, and separately the namespaces, that one prune starts
// deleting, so a control plane that lost its records cannot empty a cluster in one pass.
const maxPruneDeletes = 100

type environment struct {
	workspaceID   string
	environmentID string
}

func (a *Applier) deleteOrphanPlacements(
	ctx context.Context,
	apps []locov1alpha1.Placement,
	orphanIDs []string,
) []error {
	orphans := make(map[string]bool, len(orphanIDs))
	for _, id := range orphanIDs {
		orphans[id] = true
	}
	var errs []error
	deleted, held := 0, 0
	for idx := range apps {
		app := &apps[idx]
		placementID, _, placed := app.Placement()
		if !placed || !orphans[placementID] || !app.DeletionTimestamp.IsZero() {
			continue
		}
		if deleted == maxPruneDeletes {
			held++
			continue
		}
		precondition := client.Preconditions{UID: &app.UID, ResourceVersion: &app.ResourceVersion}
		err := a.client.Delete(ctx, app, precondition, client.PropagationPolicy(metav1.DeletePropagationForeground))
		if err == nil {
			deleted++
		} else if !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("delete Placement %s without a placement: %w", app.Name, err))
		}
	}
	warnHeldBack(ctx, "orphan Placements", deleted, held)
	return errs
}

// droppedNamespaces returns the namespaces of environments that are neither kept nor still hold a
// Placement; finalizers must finish before namespace deletion can stop their writes.
func droppedNamespaces(
	namespaces []corev1.Namespace,
	kept []*agentv1.KeepWorkspaces_Environment,
	apps []locov1alpha1.Placement,
) []corev1.Namespace {
	keep := make(map[environment]bool, len(kept)+len(apps))
	for _, item := range kept {
		keep[environment{item.GetWorkspaceId(), item.GetEnvironmentId()}] = true
	}
	for idx := range apps {
		keep[environment{apps[idx].Spec.WorkspaceID, apps[idx].Spec.EnvironmentID}] = true
	}
	var dropped []corev1.Namespace
	for idx := range namespaces {
		ns := &namespaces[idx]
		id := environment{ns.Labels[locolabels.LabelWorkspaceID], ns.Labels[locolabels.LabelEnvironmentID]}
		if !keep[id] && ns.DeletionTimestamp.IsZero() {
			dropped = append(dropped, *ns)
		}
	}
	return dropped
}

func (a *Applier) deleteNamespaces(ctx context.Context, namespaces []corev1.Namespace) []error {
	var errs []error
	deleted, held := 0, 0
	for idx := range namespaces {
		ns := &namespaces[idx]
		if deleted == maxPruneDeletes {
			held++
			continue
		}
		precondition := client.Preconditions{UID: &ns.UID, ResourceVersion: &ns.ResourceVersion}
		err := a.client.Delete(ctx, ns, precondition)
		if err == nil {
			deleted++
		} else if !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("delete workspace namespace %s: %w", ns.Name, err))
		}
	}
	warnHeldBack(ctx, "workspace namespaces", deleted, held)
	return errs
}

// warnHeldBack reports deletes maxPruneDeletes held back; the next inventory's prune lists them again.
func warnHeldBack(ctx context.Context, kind string, deleted, held int) {
	if held == 0 {
		return
	}
	slog.WarnContext(ctx, "prune limit held back deletes",
		"kind", kind,
		"deleted", deleted,
		"held_back", held,
		"limit", maxPruneDeletes,
	)
}

// unreferencedSecrets returns the staged env Secrets no Placement references.
func unreferencedSecrets(secrets []corev1.Secret, placements []locov1alpha1.Placement) []corev1.Secret {
	referenced := map[string]bool{}
	for _, placement := range placements {
		if container := placement.Spec.Container(); container != nil && container.EnvSecretRef != nil {
			referenced[container.EnvSecretRef.Name] = true
		}
	}
	var unreferenced []corev1.Secret
	for _, secret := range secrets {
		if !referenced[secret.Name] {
			unreferenced = append(unreferenced, secret)
		}
	}
	return unreferenced
}

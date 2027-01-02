package applier

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// EmptyEnvironments returns the environments whose namespace on the cluster holds no Placement.
func (a *Applier) EmptyEnvironments(ctx context.Context) ([]string, error) {
	namespaces, err := a.environmentNamespaces(ctx)
	if err != nil || len(namespaces) == 0 {
		return nil, err
	}
	placements := &locov1alpha1.PlacementList{}
	if err := a.placements.List(ctx, placements); err != nil {
		return nil, fmt.Errorf("list Placements to find empty environments: %w", err)
	}
	placed := placedEnvironments(placements.Items)
	var empty []string
	for idx := range namespaces {
		if id := namespaces[idx].Labels[locolabels.LabelEnvironmentID]; !placed[id] {
			empty = append(empty, id)
		}
	}
	return empty, nil
}

// PruneSecrets deletes the staged env Secrets no Placement references.
func (a *Applier) PruneSecrets(ctx context.Context) error {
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
	unreferenced := secrets.Items
	// The cache can miss a Placement written moments ago; the live list confirms what it needs.
	for _, reader := range []client.Reader{a.placements, a.client} {
		if len(unreferenced) == 0 {
			return nil
		}
		placements := &locov1alpha1.PlacementList{}
		if err := reader.List(ctx, placements); err != nil {
			return fmt.Errorf("list Placements to prune staged env Secrets: %w", err)
		}
		unreferenced = unreferencedSecrets(unreferenced, placements.Items)
	}
	var errs []error
	for i := range unreferenced {
		if err := a.deleteEnvSecret(ctx, &unreferenced[i]); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Prune deletes the Placements prune names, except orphans that hold data, and the namespaces of the
// environments it names that hold no Placement. A delete that fails does not stop the others; the
// errors are joined.
func (a *Applier) Prune(ctx context.Context, prune *agentv1.Prune) error {
	a.pruning.Lock()
	defer a.pruning.Unlock()
	return errors.Join(a.prunePlacements(ctx, prune), a.pruneEnvironments(ctx, prune.GetEnvironmentIds()))
}

// maxPruneDeletes caps the Placements, and separately the namespaces, that one prune starts
// deleting, so a control plane that lost its records cannot empty a cluster in one pass.
const maxPruneDeletes = 100

// maxLoggedPlacements bounds the names one log line holds.
const maxLoggedPlacements = 100

// prunePlacements deletes the Placements prune names. It logs the orphans that hold data and leaves them
// in place: a control plane restored from a backup lists none written after it.
func (a *Applier) prunePlacements(ctx context.Context, prune *agentv1.Prune) error {
	// deletedByAPI holds each named placement and whether the control plane deleted it.
	deletedByAPI := make(map[string]bool)
	for _, id := range prune.GetOrphanPlacementIds() {
		deletedByAPI[id] = false
	}
	for _, id := range prune.GetFailedDeletePlacementIds() {
		deletedByAPI[id] = true
	}
	if len(deletedByAPI) == 0 {
		return nil
	}
	cached := &locov1alpha1.PlacementList{}
	if err := a.placements.List(ctx, cached); err != nil {
		return fmt.Errorf("list Placements to prune: %w", err)
	}
	apps := cached.Items
	var errs []error
	var kept []string
	deleted, held := 0, 0
	for idx := range apps {
		app := &apps[idx]
		placementID, revision, placed := app.Placement()
		byAPI, named := deletedByAPI[placementID]
		if !placed || !named || !app.DeletionTimestamp.IsZero() {
			continue
		}
		if app.Spec.HoldsData() && !byAPI {
			kept = append(kept, client.ObjectKeyFromObject(app).String())
			continue
		}
		if deleted == maxPruneDeletes {
			held++
			continue
		}
		if byAPI {
			if err := a.markDeleted(ctx, app, revision); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		precondition := client.Preconditions{UID: &app.UID, ResourceVersion: &app.ResourceVersion}
		err := a.client.Delete(ctx, app, precondition, client.PropagationPolicy(metav1.DeletePropagationForeground))
		if err == nil {
			deleted++
		} else if !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("prune Placement %s: %w", app.Name, err))
		}
	}
	if len(kept) > 0 {
		slog.WarnContext(ctx, "kept Placements that hold data and that the control plane does not list; "+
			"delete each one by hand to delete its data",
			"count", len(kept),
			"placements", kept[:min(len(kept), maxLoggedPlacements)],
		)
	}
	warnHeldBack(ctx, "Placements", deleted, held)
	return errors.Join(errs...)
}

// environmentNamespaces lists the environment namespaces that are not terminating.
func (a *Applier) environmentNamespaces(ctx context.Context) ([]corev1.Namespace, error) {
	namespaces := &corev1.NamespaceList{}
	selector := client.MatchingLabels{
		locolabels.LabelManagedBy: locolabels.ControllerManagedBy,
		locolabels.LabelLocoApp:   "true",
	}
	if err := a.client.List(ctx, namespaces, selector, client.HasLabels{locolabels.LabelEnvironmentID}); err != nil {
		return nil, fmt.Errorf("list environment namespaces: %w", err)
	}
	return slices.DeleteFunc(namespaces.Items, func(ns corev1.Namespace) bool {
		return !ns.DeletionTimestamp.IsZero()
	}), nil
}

// placedEnvironments returns the environments that hold a Placement, one whose cleanup has not finished included.
func placedEnvironments(placements []locov1alpha1.Placement) map[string]bool {
	placed := make(map[string]bool, len(placements))
	for idx := range placements {
		placed[placements[idx].Spec.EnvironmentID] = true
	}
	return placed
}

// pruneEnvironments deletes the namespaces of the named environments. It lists the Placements live, so an
// environment that got one after the agent reported it empty stays.
func (a *Applier) pruneEnvironments(ctx context.Context, environmentIDs []string) error {
	if len(environmentIDs) == 0 {
		return nil
	}
	named := make(map[string]bool, len(environmentIDs))
	for _, id := range environmentIDs {
		named[id] = true
	}
	namespaces, err := a.environmentNamespaces(ctx)
	if err != nil {
		return err
	}
	live := &locov1alpha1.PlacementList{}
	if err := a.client.List(ctx, live); err != nil {
		return fmt.Errorf("list Placements to confirm empty environments: %w", err)
	}
	placed := placedEnvironments(live.Items)
	var errs []error
	deleted, held := 0, 0
	for idx := range namespaces {
		ns := &namespaces[idx]
		id := ns.Labels[locolabels.LabelEnvironmentID]
		if !named[id] || placed[id] {
			continue
		}
		if deleted == maxPruneDeletes {
			held++
			continue
		}
		precondition := client.Preconditions{UID: &ns.UID, ResourceVersion: &ns.ResourceVersion}
		err := a.client.Delete(ctx, ns, precondition)
		if err == nil {
			deleted++
		} else if !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("delete environment namespace %s: %w", ns.Name, err))
		}
	}
	warnHeldBack(ctx, "environment namespaces", deleted, held)
	return errors.Join(errs...)
}

// warnHeldBack reports deletes maxPruneDeletes held back; the next inventory interval's prune names them again.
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
		if ref := placement.Spec.EnvSecretRef(); ref != nil {
			referenced[ref.Name] = true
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

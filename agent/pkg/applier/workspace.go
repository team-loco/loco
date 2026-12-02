package applier

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// KeepWorkspaces prunes namespaces after their Placements finish deleting.
func (a *Applier) KeepWorkspaces(
	ctx context.Context,
	kept []*agentv1.KeepWorkspaces_Environment,
	orphanIDs []string,
) error {
	keep := make(map[environment]bool)
	for _, item := range kept {
		keep[environment{item.GetWorkspaceId(), item.GetEnvironmentId()}] = true
	}
	remaining, err := a.deleteOrphanPlacements(ctx, orphanIDs)
	if err != nil {
		return err
	}
	namespaces := &corev1.NamespaceList{}
	selector := client.MatchingLabels{
		locolabels.LabelManagedBy: locolabels.ControllerManagedBy,
		locolabels.LabelLocoApp:   "true",
	}
	if err := a.client.List(ctx, namespaces, selector, client.HasLabels{locolabels.LabelWorkspaceID}); err != nil {
		return fmt.Errorf("list workspace namespaces: %w", err)
	}
	for idx := range namespaces.Items {
		ns := &namespaces.Items[idx]
		id := environment{ns.Labels[locolabels.LabelWorkspaceID], ns.Labels[locolabels.LabelEnvironmentID]}
		// Finalizers must finish before namespace deletion can stop their writes.
		if keep[id] || remaining[id] {
			continue
		}
		precondition := client.Preconditions{UID: &ns.UID, ResourceVersion: &ns.ResourceVersion}
		err := a.client.Delete(ctx, ns, precondition)
		if client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("delete workspace namespace %s: %w", ns.Name, err)
		}
	}
	return nil
}

type environment struct {
	workspaceID   string
	environmentID string
}

// deleteOrphanPlacements deletes orphan Placements and returns environments that still hold Placements.
func (a *Applier) deleteOrphanPlacements(ctx context.Context, orphanIDs []string) (map[environment]bool, error) {
	orphans := make(map[string]bool, len(orphanIDs))
	for _, id := range orphanIDs {
		orphans[id] = true
	}
	// Read sources first so a newly staged Secret follows its Placement in the snapshot.
	var secrets corev1.SecretList
	if err := a.client.List(
		ctx,
		&secrets,
		client.InNamespace(a.namespace),
		client.HasLabels{locov1alpha1.KeyPlacementID},
	); err != nil {
		return nil, fmt.Errorf("list staged env Secrets: %w", err)
	}
	apps := &locov1alpha1.PlacementList{}
	if err := a.client.List(ctx, apps); err != nil {
		return nil, fmt.Errorf("list Placements for workspace teardown: %w", err)
	}
	remaining := make(map[environment]bool)
	for idx := range apps.Items {
		app := &apps.Items[idx]
		id := environment{app.Spec.WorkspaceID, app.Spec.EnvironmentID}
		remaining[id] = true
		placementID, _, placed := app.Placement()
		if !placed || !orphans[placementID] {
			continue
		}
		precondition := client.Preconditions{UID: &app.UID, ResourceVersion: &app.ResourceVersion}
		err := a.client.Delete(ctx, app, precondition, client.PropagationPolicy(metav1.DeletePropagationForeground))
		if client.IgnoreNotFound(err) != nil {
			return nil, fmt.Errorf("delete Placement %s without a placement: %w", app.Name, err)
		}
	}
	if err := a.pruneStagedEnvSecrets(ctx, secrets.Items, apps.Items); err != nil {
		return nil, err
	}
	return remaining, nil
}

// pruneStagedEnvSecrets removes source values after their Placement stops referencing them.
func (a *Applier) pruneStagedEnvSecrets(
	ctx context.Context,
	secrets []corev1.Secret,
	placements []locov1alpha1.Placement,
) error {
	referenced := map[string]bool{}
	for _, placement := range placements {
		if container := placement.Spec.Container(); container != nil && container.EnvSecretRef != nil {
			referenced[container.EnvSecretRef.Name] = true
		}
	}
	for i := range secrets {
		secret := &secrets[i]
		if referenced[secret.Name] {
			continue
		}
		if err := a.deleteEnvSecret(ctx, secret); err != nil {
			return err
		}
	}
	return nil
}

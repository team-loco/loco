package applier

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// KeepWorkspaces prunes namespaces after their Applications finish deleting.
func (a *Applier) KeepWorkspaces(ctx context.Context, kept []*agentv1.KeepWorkspaces_Workspace) error {
	keep := make(map[environment]bool)
	for _, workspace := range kept {
		for _, id := range workspace.GetEnvironmentIds() {
			keep[environment{workspace.GetWorkspaceId(), id}] = true
		}
	}
	remaining, err := a.deleteApplications(ctx, keep)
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

// deleteApplications returns environments whose Applications still need to finish deleting.
func (a *Applier) deleteApplications(ctx context.Context, keep map[environment]bool) (map[environment]bool, error) {
	apps := &locov1alpha1.ApplicationList{}
	if err := a.client.List(ctx, apps, client.InNamespace(a.namespace)); err != nil {
		return nil, fmt.Errorf("list applications for workspace teardown: %w", err)
	}
	remaining := make(map[environment]bool)
	for idx := range apps.Items {
		app := &apps.Items[idx]
		id := environment{app.Spec.WorkspaceID, app.Spec.EnvironmentID}
		if keep[id] {
			continue
		}
		remaining[id] = true
		if _, _, placed := app.Placement(); !placed {
			continue
		}
		precondition := client.Preconditions{UID: &app.UID, ResourceVersion: &app.ResourceVersion}
		err := a.client.Delete(ctx, app, precondition)
		if client.IgnoreNotFound(err) != nil {
			return nil, fmt.Errorf("delete application %s of a dropped workspace: %w", app.Name, err)
		}
	}
	return remaining, nil
}

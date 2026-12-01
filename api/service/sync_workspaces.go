package service

import (
	"context"
	"fmt"
	"time"

	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
)

// sendKeptWorkspaces keeps environments with an open placement window or one closed within the grace.
func (ss *syncSession) sendKeptWorkspaces(ctx context.Context) error {
	environments, err := ss.server.queries.ListClusterEnvironmentsSince(ctx, genDb.ListClusterEnvironmentsSinceParams{
		ClusterID: ss.clusterID,
		Since:     time.Now().Add(-ss.server.config.WorkspaceNamespaceGrace),
	})
	if err != nil {
		return fmt.Errorf("list the cluster's environments: %w", err)
	}
	kept := &agentv1.KeepWorkspaces{}
	workspaces := make(map[string]*agentv1.KeepWorkspaces_Workspace)
	for _, environment := range environments {
		id := environment.WorkspaceID.String()
		workspace := workspaces[id]
		if workspace == nil {
			workspace = &agentv1.KeepWorkspaces_Workspace{WorkspaceId: id}
			workspaces[id] = workspace
			kept.Workspaces = append(kept.Workspaces, workspace)
		}
		workspace.EnvironmentIds = append(workspace.EnvironmentIds, environment.EnvironmentID.String())
	}
	msg := &agentv1.SyncResponse{Message: &agentv1.SyncResponse_KeepWorkspaces{
		KeepWorkspaces: kept,
	}}
	if err := ss.sendFn(msg); err != nil {
		return fmt.Errorf("send kept workspaces: %w", err)
	}
	return nil
}

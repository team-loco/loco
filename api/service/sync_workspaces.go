package service

import (
	"context"
	"fmt"
	"time"

	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
)

// sendKeptWorkspaces keeps environments with an open placement window or one closed within the grace.
func (ss *syncSession) sendKeptWorkspaces(ctx context.Context, orphanIDs []string) error {
	environments, err := ss.server.queries.ListClusterEnvironmentsSince(ctx, genDb.ListClusterEnvironmentsSinceParams{
		ClusterID: ss.clusterID,
		Since:     time.Now().Add(-ss.server.config.WorkspaceNamespaceGrace),
	})
	if err != nil {
		return fmt.Errorf("list the cluster's environments: %w", err)
	}
	kept := &agentv1.KeepWorkspaces{OrphanPlacementIds: orphanIDs}
	for _, environment := range environments {
		kept.Environments = append(kept.Environments, &agentv1.KeepWorkspaces_Environment{
			WorkspaceId: environment.WorkspaceID.String(), EnvironmentId: environment.EnvironmentID.String(),
		})
	}
	msg := &agentv1.SyncResponse{Message: &agentv1.SyncResponse_KeepWorkspaces{
		KeepWorkspaces: kept,
	}}
	if err := ss.sendFn(msg); err != nil {
		return fmt.Errorf("send kept workspaces: %w", err)
	}
	return nil
}

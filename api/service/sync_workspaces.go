package service

import (
	"context"
	"fmt"
	"time"

	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
)

// Matches KeepWorkspaces.orphan_placement_ids and agent/inventory.go's inventoryChunkEntries.
const orphanPlacementChunkEntries = 1000

// sendKeptWorkspaces keeps environments with an open placement window or one closed within the grace.
func (ss *syncSession) sendKeptWorkspaces(ctx context.Context, unlisted unlistedPlacements) error {
	environments, err := ss.server.queries.ListClusterEnvironmentsSince(ctx, genDb.ListClusterEnvironmentsSinceParams{
		ClusterID: ss.clusterID,
		Since:     time.Now().Add(-ss.server.config.WorkspaceNamespaceGrace),
	})
	if err != nil {
		return fmt.Errorf("list the cluster's environments: %w", err)
	}
	kept := &agentv1.KeepWorkspaces{}
	for _, environment := range environments {
		kept.Environments = append(kept.Environments, &agentv1.KeepWorkspaces_Environment{
			WorkspaceId: environment.WorkspaceID.String(), EnvironmentId: environment.EnvironmentID.String(),
		})
	}
	for {
		n := min(len(unlisted.orphans), orphanPlacementChunkEntries)
		m := min(len(unlisted.failedDeletes), orphanPlacementChunkEntries)
		kept.OrphanPlacementIds = unlisted.orphans[:n]
		kept.FailedDeletePlacementIds = unlisted.failedDeletes[:m]
		msg := &agentv1.SyncResponse{Message: &agentv1.SyncResponse_KeepWorkspaces{KeepWorkspaces: kept}}
		if err := ss.sendFn(msg); err != nil {
			return fmt.Errorf("send kept workspaces: %w", err)
		}
		unlisted = unlistedPlacements{orphans: unlisted.orphans[n:], failedDeletes: unlisted.failedDeletes[m:]}
		if len(unlisted.orphans) == 0 && len(unlisted.failedDeletes) == 0 {
			return nil
		}
		kept = &agentv1.KeepWorkspaces{Environments: kept.GetEnvironments()}
	}
}

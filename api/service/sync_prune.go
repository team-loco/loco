package service

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
)

// Matches the list limits of the Prune message.
const pruneChunkEntries = 1000

// pruneEnvironments names the empty environments the cluster no longer keeps: the deleted ones, and those whose
// last placement there left before the grace.
func (ss *syncSession) pruneEnvironments(ctx context.Context, empty *agentv1.EmptyEnvironments) error {
	ids := make([]uuid.UUID, 0, len(empty.GetEnvironmentIds()))
	for _, text := range empty.GetEnvironmentIds() {
		id, err := uuid.Parse(text)
		if err != nil {
			slog.WarnContext(ctx, "ignoring an empty environment with an invalid id",
				"cluster_id", ss.clusterID, "environment_id", text)
			continue
		}
		ids = append(ids, id)
	}
	unplaced, err := ss.server.queries.ListUnplacedEnvironments(ctx, genDb.ListUnplacedEnvironmentsParams{
		Ids:       ids,
		ClusterID: ss.clusterID,
		Since:     time.Now().Add(-ss.server.config.WorkspaceNamespaceGrace),
	})
	if err != nil {
		return fmt.Errorf("list the environments to prune: %w", err)
	}
	if len(unplaced) == 0 {
		return nil
	}
	prune := &agentv1.Prune{}
	for _, id := range unplaced {
		prune.EnvironmentIds = append(prune.EnvironmentIds, id.String())
	}
	return ss.sendPrune(prune)
}

// prunePlacements names the placements the cluster holds that no other message covers.
func (ss *syncSession) prunePlacements(unlisted unlistedPlacements) error {
	for len(unlisted.orphans) > 0 || len(unlisted.failedDeletes) > 0 {
		n := min(len(unlisted.orphans), pruneChunkEntries)
		m := min(len(unlisted.failedDeletes), pruneChunkEntries)
		if err := ss.sendPrune(&agentv1.Prune{
			OrphanPlacementIds:       unlisted.orphans[:n],
			FailedDeletePlacementIds: unlisted.failedDeletes[:m],
		}); err != nil {
			return err
		}
		unlisted = unlistedPlacements{orphans: unlisted.orphans[n:], failedDeletes: unlisted.failedDeletes[m:]}
	}
	return nil
}

func (ss *syncSession) sendPrune(prune *agentv1.Prune) error {
	if err := ss.sendFn(&agentv1.SyncResponse{Message: &agentv1.SyncResponse_Prune{Prune: prune}}); err != nil {
		return fmt.Errorf("send prune: %w", err)
	}
	return nil
}

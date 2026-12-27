package service

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/advisorylock"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
)

const (
	buildQueuedMessage    = "queued"
	buildNoClusterMessage = "Waiting for a cluster that accepts builds"
	buildTurnMessage      = "Waiting for another build to finish: the organization runs %s at once"

	// WaitingBuildsInterval is how often one replica starts the builds that waited for another to finish.
	WaitingBuildsInterval = 5 * time.Second
	// waitingBuildsBudget ends a run before the next one is due.
	waitingBuildsBudget = WaitingBuildsInterval - time.Second
	// orgStartTimeout bounds one organization's share of a run.
	orgStartTimeout = time.Second
)

// WaitingBuildStarter starts the queued builds that wait for another build of their organization to finish.
type WaitingBuildStarter struct {
	db     *pgxpool.Pool
	builds buildRecorder
}

func NewWaitingBuildStarter(
	db *pgxpool.Pool,
	config BuildConfig,
	counts *configv1.CountLimits,
) *WaitingBuildStarter {
	return &WaitingBuildStarter{db: db, builds: buildRecorder{config: config, counts: counts}}
}

// Run starts what each organization has room for, and logs errors because a failed job waits out a retry backoff.
func (s *WaitingBuildStarter) Run(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, waitingBuildsBudget)
	defer cancel()
	ctx = events.WithProducer(ctx, events.Producer{Type: genDb.ProducerTypeScheduler})
	queries := genDb.New(s.db)
	if err := s.builds.explainWaitingBuilds(ctx, queries, nil); err != nil {
		slog.ErrorContext(ctx, "explain waiting builds", "error", err)
	}
	orgIDs, err := queries.ListOrgsWithBuildsToStart(ctx, genDb.ListOrgsWithBuildsToStartParams{
		SilentAfterSeconds: s.builds.config.ClusterSilentAfter.Seconds(),
		DefaultLimit:       limits.ConcurrentBuildsPerOrg.Value(s.builds.counts),
	})
	if err != nil {
		slog.ErrorContext(ctx, "list organizations with builds to start", "error", err)
		return nil
	}
	for done, orgID := range orgIDs {
		if ctx.Err() != nil {
			slog.WarnContext(ctx, "waiting builds left for the next run", "organizations", len(orgIDs)-done)
			return nil
		}
		if err = s.startOrgBuilds(ctx, orgID); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "start waiting builds", "org_id", orgID, "error", err)
		}
	}
	return nil
}

func (s *WaitingBuildStarter) startOrgBuilds(ctx context.Context, orgID uuid.UUID) error {
	ctx, cancel := context.WithTimeout(ctx, orgStartTimeout)
	defer cancel()
	return withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if err := lockOrgBuilds(ctx, qtx, orgID); err != nil {
			return err
		}
		return s.builds.startWaitingBuilds(ctx, qtx, orgID, nil)
	})
}

// lockOrgBuilds orders the transactions that start the organization's builds.
func lockOrgBuilds(ctx context.Context, qtx *genDb.Queries, orgID uuid.UUID) error {
	if err := qtx.LockOrgBuilds(ctx, genDb.LockOrgBuildsParams{
		Class: advisorylock.OrgBuilds, OrgID: orgID,
	}); err != nil {
		return fmt.Errorf("lock organization builds: %w", err)
	}
	return nil
}

// startWaitingBuilds starts the oldest waiting builds while there is room, or onlyID alone, under lockOrgBuilds.
func (s buildRecorder) startWaitingBuilds(
	ctx context.Context,
	qtx *genDb.Queries,
	orgID uuid.UUID,
	onlyID *uuid.UUID,
) error {
	effective, err := limits.ForOrg(ctx, qtx, s.counts, orgID)
	if err != nil {
		return err
	}
	limit, err := limits.ConcurrentBuildsPerOrg.Get(effective)
	if err != nil {
		return err
	}
	silentAfter := s.config.ClusterSilentAfter.Seconds()
	held, err := qtx.CountOrgStartedBuilds(ctx, genDb.CountOrgStartedBuildsParams{
		OrgID: orgID, SilentAfterSeconds: silentAfter,
	})
	if err != nil {
		return fmt.Errorf("count started builds: %w", err)
	}
	builds, err := qtx.StartWaitingBuilds(ctx, genDb.StartWaitingBuildsParams{
		OrgID:              orgID,
		OnlyID:             onlyID,
		MaxBuilds:          max(limit-int32(held), 0),
		SilentAfterSeconds: silentAfter,
		Message:            buildQueuedMessage,
	})
	if err != nil {
		return fmt.Errorf("start waiting builds: %w", err)
	}
	var clusters []uuid.UUID
	for _, build := range builds {
		clusters = append(clusters, build.ClusterID)
		if err = events.Observe(ctx, qtx, events.Observation{
			Type:          events.BuildStarted,
			EnvironmentID: build.OriginEnvironmentID,
			ResourceID:    new(build.ResourceID),
			SubjectType:   events.SubjectBuild,
			SubjectID:     new(build.ID),
			Data: map[string]any{
				events.FieldResourceID: build.ResourceID.String(),
				events.FieldClusterID:  build.ClusterID.String(),
			},
		}); err != nil {
			return err
		}
	}
	return notifyClusters(ctx, qtx, clusters)
}

// explainWaitingBuilds records what every waiting build, or onlyID alone, waits for.
func (s buildRecorder) explainWaitingBuilds(ctx context.Context, queries *genDb.Queries, onlyID *uuid.UUID) error {
	if err := queries.ExplainWaitingBuilds(ctx, genDb.ExplainWaitingBuildsParams{
		OnlyID:             onlyID,
		SilentAfterSeconds: s.config.ClusterSilentAfter.Seconds(),
		DefaultLimit:       limits.ConcurrentBuildsPerOrg.Value(s.counts),
		TurnMessage:        buildTurnMessage,
		ClusterMessage:     buildNoClusterMessage,
	}); err != nil {
		return fmt.Errorf("record what builds wait for: %w", err)
	}
	return nil
}

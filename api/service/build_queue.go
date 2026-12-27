package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/advisorylock"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
)

const (
	buildQueuedMessage     = "queued"
	buildNoClusterMessage  = "Waiting for a cluster that accepts builds"
	buildTurnMessage       = "Waiting for another build to finish: the organization runs %d builds at once"
	buildSingleTurnMessage = "Waiting for another build to finish: the organization runs 1 build at once"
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

// Run starts the waiting builds of each organization below its limit, in a transaction of its own. An
// organization that fails stays for the next run and holds up no other.
func (s *WaitingBuildStarter) Run(ctx context.Context) error {
	orgIDs, err := genDb.New(s.db).ListOrgsWithBuildsToStart(ctx, genDb.ListOrgsWithBuildsToStartParams{
		SilentAfterSeconds: s.builds.config.ClusterSilentAfter.Seconds(),
		DefaultLimit:       limits.ConcurrentBuildsPerOrg.Value(s.builds.counts),
	})
	if err != nil {
		return fmt.Errorf("list organizations with builds to start: %w", err)
	}
	var errs []error
	for _, orgID := range orgIDs {
		if err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
			if lockErr := lockOrgBuilds(ctx, qtx, orgID); lockErr != nil {
				return lockErr
			}
			return s.builds.startWaitingBuilds(ctx, qtx, orgID)
		}); err != nil {
			errs = append(errs, fmt.Errorf("start waiting builds of organization %s: %w", orgID, err))
		}
	}
	return errors.Join(errs...)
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

// startWaitingBuilds sends the organization's oldest waiting builds to their clusters while it runs fewer
// than its limit, and records what the others wait for. The caller holds lockOrgBuilds.
func (s buildRecorder) startWaitingBuilds(ctx context.Context, qtx *genDb.Queries, orgID uuid.UUID) error {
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
	started, err := qtx.StartWaitingBuilds(ctx, genDb.StartWaitingBuildsParams{
		OrgID:              orgID,
		MaxBuilds:          max(limit-int32(held), 0),
		SilentAfterSeconds: silentAfter,
		Message:            buildQueuedMessage,
	})
	if err != nil {
		return fmt.Errorf("start waiting builds: %w", err)
	}
	var clusters []uuid.UUID
	for _, build := range started {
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
	if err = notifyClusters(ctx, qtx, clusters); err != nil {
		return err
	}
	message := buildSingleTurnMessage
	if limit > 1 {
		message = fmt.Sprintf(buildTurnMessage, limit)
	}
	if err = qtx.ExplainWaitingBuilds(ctx, genDb.ExplainWaitingBuildsParams{
		OrgID: orgID, SilentAfterSeconds: silentAfter, TurnMessage: message, ClusterMessage: buildNoClusterMessage,
	}); err != nil {
		return fmt.Errorf("record what builds wait for: %w", err)
	}
	return nil
}

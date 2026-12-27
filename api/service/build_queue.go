package service

import (
	"context"
	"errors"
	"fmt"
	"slices"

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
			targets, targetErr := s.builds.lockBuildTargets(ctx, qtx)
			if targetErr != nil {
				return targetErr
			}
			return s.builds.startWaitingBuilds(ctx, qtx, orgID, targets)
		}); err != nil {
			errs = append(errs, fmt.Errorf("start waiting builds of organization %s: %w", orgID, err))
		}
	}
	return errors.Join(errs...)
}

// lockOrgBuilds orders the transactions that start the organization's builds. A transaction takes it
// before the locks on resources, clusters and builds.
func lockOrgBuilds(ctx context.Context, qtx *genDb.Queries, orgID uuid.UUID) error {
	if err := qtx.LockOrgBuilds(ctx, genDb.LockOrgBuildsParams{
		Class: advisorylock.OrgBuilds, OrgID: orgID,
	}); err != nil {
		return fmt.Errorf("lock organization builds: %w", err)
	}
	return nil
}

// buildTargets pairs each platform that can be built with the cluster that builds it.
type buildTargets struct {
	platforms []string
	clusters  []uuid.UUID
}

// lockBuildTargets reads the build cluster of each platform and holds off its removal until the transaction ends.
func (s buildRecorder) lockBuildTargets(ctx context.Context, qtx *genDb.Queries) (buildTargets, error) {
	rows, err := qtx.ListBuildTargets(ctx, s.config.ClusterSilentAfter.Seconds())
	if err != nil {
		return buildTargets{}, fmt.Errorf("list build clusters: %w", err)
	}
	var targets buildTargets
	for _, row := range rows {
		if err = lockAssignableCluster(ctx, qtx, row.ClusterID, true, row.Platform); err != nil {
			return buildTargets{}, err
		}
		targets.platforms = append(targets.platforms, row.Platform)
		targets.clusters = append(targets.clusters, row.ClusterID)
	}
	return targets, nil
}

// startWaitingBuilds sends the organization's oldest waiting builds to their clusters while it runs fewer
// than its limit, and records what the others wait for. The caller holds lockOrgBuilds.
func (s buildRecorder) startWaitingBuilds(
	ctx context.Context,
	qtx *genDb.Queries,
	orgID uuid.UUID,
	targets buildTargets,
) error {
	effective, err := limits.ForOrg(ctx, qtx, s.counts, orgID)
	if err != nil {
		return err
	}
	limit, err := limits.ConcurrentBuildsPerOrg.Get(effective)
	if err != nil {
		return err
	}
	started, err := qtx.CountOrgStartedBuilds(ctx, genDb.CountOrgStartedBuildsParams{
		OrgID: orgID, SilentAfterSeconds: s.config.ClusterSilentAfter.Seconds(),
	})
	if err != nil {
		return fmt.Errorf("count started builds: %w", err)
	}
	if free := int64(limit) - started; free > 0 {
		if err = startOldestBuilds(ctx, qtx, orgID, targets, int32(free)); err != nil {
			return err
		}
	}
	turnMessage := buildSingleTurnMessage
	if limit > 1 {
		turnMessage = fmt.Sprintf(buildTurnMessage, limit)
	}
	if err = qtx.ExplainWaitingBuilds(ctx, genDb.ExplainWaitingBuildsParams{
		OrgID:          orgID,
		Platforms:      targets.platforms,
		TurnMessage:    turnMessage,
		ClusterMessage: buildNoClusterMessage,
	}); err != nil {
		return fmt.Errorf("record what builds wait for: %w", err)
	}
	return nil
}

func startOldestBuilds(
	ctx context.Context,
	qtx *genDb.Queries,
	orgID uuid.UUID,
	targets buildTargets,
	most int32,
) error {
	builds, err := qtx.StartWaitingBuilds(ctx, genDb.StartWaitingBuildsParams{
		OrgID:      orgID,
		Platforms:  targets.platforms,
		ClusterIds: targets.clusters,
		MaxBuilds:  most,
		Message:    buildQueuedMessage,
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

func (t buildTargets) has(platform string) bool {
	return slices.Contains(t.platforms, platform)
}

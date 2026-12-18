package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/appdomain"
	"github.com/team-loco/loco/api/purge"
	"github.com/team-loco/loco/internal/locofile"
)

// tearDownPreview deletes a preview environment and everything it runs, in the caller's
// transaction, which holds the environment's lock and no resource's. Its placements are marked deleted for the
// agents to remove, the builds its deploys started are canceled, its buckets are queued for
// purge, and its deployments go with the environment. The agents drop its namespaces at their
// next inventory: a deleted environment is never kept. record writes the audit record, as the
// request's principal or as Loco itself.
func tearDownPreview(
	ctx context.Context,
	tx pgx.Tx,
	purges *purge.Queue,
	env genDb.Environment,
	record func(context.Context, genDb.Querier, audit.Action) error,
) error {
	// It deletes an environment with deployments, so it holds every resource of the workspace.
	if _, err := genDb.New(tx).LockWorkspaceResources(ctx, env.WorkspaceID); err != nil {
		return fmt.Errorf("lock workspace resources: %w", err)
	}
	return tearDownLockedPreview(ctx, tx, purges, env, record)
}

// tearDownLockedPreview is tearDownPreview in a transaction that holds every resource of the
// preview's workspace.
func tearDownLockedPreview(
	ctx context.Context,
	tx pgx.Tx,
	purges *purge.Queue,
	env genDb.Environment,
	record func(context.Context, genDb.Querier, audit.Action) error,
) error {
	if !isPreview(env) {
		return fmt.Errorf("tear down environment %s: it is not a preview", env.ID)
	}
	qtx := genDb.New(tx)
	removed, err := qtx.MarkEnvironmentPlacementsDeleted(ctx, env.ID)
	if err != nil {
		return fmt.Errorf("mark preview placements deleted: %w", err)
	}
	byResource := make(map[uuid.UUID][]genDb.MarkPlacementDeletedRow)
	for _, row := range removed {
		byResource[row.ResourceID] = append(byResource[row.ResourceID], genDb.MarkPlacementDeletedRow{
			ID: row.ID, ClusterID: row.ClusterID, DesiredRevision: row.DesiredRevision,
		})
	}
	// Sorted, so concurrent teardowns close placement windows in the same order.
	resources := slices.SortedFunc(
		maps.Keys(byResource),
		func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) },
	)
	for _, resourceID := range resources {
		if err = notifyRemovedPlacements(ctx, qtx, resourceID, byResource[resourceID]); err != nil {
			return err
		}
	}
	// The builds belong to resources the preview leaves; canceled, a queued one never starts.
	actionID := uuid.Must(uuid.NewV7())
	builds, err := qtx.ListEnvironmentActiveBuilds(ctx, &env.ID)
	if err != nil {
		return fmt.Errorf("list preview builds: %w", err)
	}
	for _, build := range builds {
		_, cancelErr := cancelBuildTx(
			ctx,
			qtx,
			build.ID,
			build.ResourceID,
			actionID,
			"canceled: the preview was deleted",
		)
		if cancelErr != nil && !errors.Is(cancelErr, pgx.ErrNoRows) {
			return cancelErr
		}
	}
	buckets, err := qtx.ListEnvironmentBucketNames(ctx, env.ID)
	if err != nil {
		return fmt.Errorf("list preview buckets: %w", err)
	}
	for _, job := range purge.Buckets(buckets) {
		if err = purges.Enqueue(ctx, tx, job); err != nil {
			return err
		}
	}
	if err = qtx.DeleteEnvironmentDeployments(ctx, env.ID); err != nil {
		return fmt.Errorf("delete preview deployments: %w", err)
	}
	if err = qtx.DeleteEnvironment(ctx, env.ID); err != nil {
		return fmt.Errorf("delete preview environment: %w", err)
	}
	return record(ctx, qtx, audit.Action{
		ID:            actionID,
		Name:          audit.EnvironmentDeleted,
		EnvironmentID: new(env.ID),
		WorkspaceID:   new(env.WorkspaceID),
		Target:        audit.Target{Type: events.SubjectEnvironment, ID: new(env.ID), Name: env.Name},
		Data:          map[string]any{events.FieldName: env.Name},
	})
}

// previewSlug matches the slugs of preview environments, which no other environment takes.
var previewSlug = regexp.MustCompile(`^(` + appdomain.PreviewSlug + `)$`)

// reservedForPreviews says whether a standard environment's name or slug would take one only
// previews take. Names compare without case, as their uniqueness does.
func reservedForPreviews(key string) bool {
	key = strings.ToLower(key)
	return key == locofile.PreviewEnvironment || previewSlug.MatchString(key)
}

// isPreview says whether env is a preview environment.
func isPreview(env genDb.Environment) bool {
	return env.Kind == genDb.EnvironmentKindPreview
}

// previewSlugOf is env's slug when env is a preview, the form appdomain.Match takes, and empty
// for a standard environment.
func previewSlugOf(env genDb.Environment) string {
	if isPreview(env) {
		return env.Slug
	}
	return ""
}

// previewSweepBatch is the number of expired previews a sweep lists at a time.
const previewSweepBatch = 100

// previewSweepMargin is the time before its deadline at which a sweep stops listing previews.
const previewSweepMargin = time.Minute

// PreviewSweeper tears down previews past their expiry.
type PreviewSweeper struct {
	db     *pgxpool.Pool
	purges *purge.Queue
}

// NewPreviewSweeper returns a sweeper of the previews in db that queues the purge of their
// buckets on purges.
func NewPreviewSweeper(db *pgxpool.Pool, purges *purge.Queue) *PreviewSweeper {
	return &PreviewSweeper{db: db, purges: purges}
}

// Run tears down each expired preview in a transaction of its own, in expiry order, until none
// is left or ctx's deadline is near. A preview that fails stays for the next run and holds up no
// other.
func (s *PreviewSweeper) Run(ctx context.Context) error {
	now := time.Now()
	deadline, hasDeadline := ctx.Deadline()
	params := genDb.ListExpiredPreviewsParams{
		Now: now, AfterExpiresAt: time.Time{}, AfterID: uuid.Nil, MaxPreviews: previewSweepBatch,
	}
	var errs []error
	for !hasDeadline || time.Until(deadline) > previewSweepMargin {
		expired, err := genDb.New(s.db).ListExpiredPreviews(ctx, params)
		if err != nil {
			return errors.Join(append(errs, fmt.Errorf("list expired previews: %w", err))...)
		}
		for _, preview := range expired {
			if err = s.expire(ctx, preview.EnvironmentID, now); err != nil {
				errs = append(errs, err)
			}
		}
		if len(expired) < previewSweepBatch {
			break
		}
		last := expired[len(expired)-1]
		params.AfterExpiresAt, params.AfterID = last.ExpiresAt, last.EnvironmentID
	}
	return errors.Join(errs...)
}

func (s *PreviewSweeper) expire(ctx context.Context, envID uuid.UUID, now time.Time) error {
	return inTx(ctx, s.db, func(tx pgx.Tx) error {
		qtx := genDb.New(tx)
		_, err := lockEnvironment(ctx, qtx, envID)
		if errors.Is(err, ErrEnvironmentNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		// The preview may have been extended or redeployed since it was listed.
		preview, err := qtx.GetPreview(ctx, envID)
		if err != nil {
			return fmt.Errorf("get preview %s: %w", envID, err)
		}
		if preview.ExpiresAt.After(now) {
			return nil
		}
		env, err := qtx.GetEnvironmentByID(ctx, envID)
		if err != nil {
			return fmt.Errorf("get preview environment %s: %w", envID, err)
		}
		return tearDownPreview(ctx, tx, s.purges, env, audit.RecordSystem)
	})
}

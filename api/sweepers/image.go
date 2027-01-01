package sweepers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	"github.com/team-loco/loco/internal/contextcause"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/imagepath"
	"github.com/team-loco/loco/api/pkg/registryclient"
	"github.com/team-loco/loco/api/pkg/tracing"
	"github.com/team-loco/loco/internal/tracespan"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	"go.opentelemetry.io/otel/attribute"
)

const (
	uuidVersionTimeOrdered = 7
	manifestDeleteTimeout  = 5 * time.Second
	maxRegistryFailures    = 10

	imageSweepSpan         = "image.sweep"
	imagesDeletedAttr      = "loco.sweep.images_deleted"
	orphanRepositoriesAttr = "loco.sweep.orphan_repositories"
	orphanManifestsAttr    = "loco.sweep.orphan_manifests"
	staleTagsAttr          = "loco.sweep.stale_tags"
)

type ImageRegistry interface {
	DeleteManifest(ctx context.Context, path, digest string) error
	Repositories(ctx context.Context, after string, limit int) ([]string, error)
	Tags(ctx context.Context, path string) ([]string, error)
	TagDigest(ctx context.Context, path, tag string) (string, error)
}

type ImageSweepConfig struct {
	RegistryHost    string
	RegistryPrefix  string
	Retention       int32
	Interval        time.Duration
	BuildBatch      int32
	RepositoryBatch int
	TagBatch        int
	TagMinAge       time.Duration
}

type ImageSweepResult struct {
	ImagesDeleted      int
	OrphanRepositories int
	OrphanManifests    int
	StaleTags          int
}

type ImageSweeper struct {
	db       *pgxpool.Pool
	queries  genDb.Querier
	registry ImageRegistry
	config   ImageSweepConfig
	now      func() time.Time
}

func NewImageSweeper(
	db *pgxpool.Pool,
	queries genDb.Querier,
	registry ImageRegistry,
	config ImageSweepConfig,
) *ImageSweeper {
	return &ImageSweeper{
		db:       db,
		queries:  queries,
		registry: registry,
		config:   config,
		now:      time.Now,
	}
}

// Run sweeps once in a span and logs what it did.
func (s *ImageSweeper) Run(ctx context.Context) error {
	ctx, span := tracing.Start(ctx, imageSweepSpan)
	result, err := s.Sweep(ctx)
	span.SetAttributes(
		attribute.Int(imagesDeletedAttr, result.ImagesDeleted),
		attribute.Int(orphanRepositoriesAttr, result.OrphanRepositories),
		attribute.Int(orphanManifestsAttr, result.OrphanManifests),
		attribute.Int(staleTagsAttr, result.StaleTags),
	)
	tracespan.End(span, err)
	if result.ImagesDeleted+result.OrphanManifests+result.StaleTags > 0 {
		slog.InfoContext(ctx, "image sweep finished",
			"imagesDeleted", result.ImagesDeleted,
			"orphanRepositories", result.OrphanRepositories,
			"orphanManifests", result.OrphanManifests,
			"staleTags", result.StaleTags,
		)
	}
	return err
}

func (s *ImageSweeper) Sweep(ctx context.Context) (ImageSweepResult, error) {
	var result ImageSweepResult
	var failures registryFailures
	deleted, err := s.deleteExpiredImages(ctx, &failures)
	result.ImagesDeleted = deleted
	if err != nil {
		return result, err
	}
	err = s.sweepRepositories(ctx, &failures, &result)
	return result, err
}

// registryFailures counts the images, tags and repositories that failed in a row.
type registryFailures int

// add returns an error once maxRegistryFailures is reached.
func (f *registryFailures) add(err error) error {
	*f++
	if *f < maxRegistryFailures {
		return nil
	}
	return fmt.Errorf("image sweep stopped after %d failures in a row: %w", *f, err)
}

func (s *ImageSweeper) deleteExpiredImages(ctx context.Context, failures *registryFailures) (int, error) {
	rows, err := s.queries.ListDeletableBuildImages(ctx, genDb.ListDeletableBuildImagesParams{
		Keep:      s.config.Retention,
		MaxBuilds: s.config.BuildBatch,
	})
	if err != nil {
		return 0, fmt.Errorf("list deletable build images: %w", err)
	}
	deleted := 0
	for _, row := range rows {
		removed, deleteErr := s.deleteBuildImage(ctx, row.ID)
		if ctx.Err() != nil {
			return deleted, context.Cause(ctx)
		}
		if deleteErr != nil {
			slog.WarnContext(ctx, "failed to delete build image", "buildId", row.ID, "error", deleteErr)
			if stopErr := failures.add(deleteErr); stopErr != nil {
				return deleted, stopErr
			}
			continue
		}
		if removed {
			*failures = 0
			deleted++
		}
	}
	return deleted, nil
}

// deleteBuildImage reserves the image before deletion and records confirmation after both deletes.
func (s *ImageSweeper) deleteBuildImage(ctx context.Context, buildID uuid.UUID) (bool, error) {
	var marked *genDb.ListDeletableBuildImagesRow
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		qtx := genDb.New(tx)
		deletedAt, lockErr := qtx.LockBuildImageForDelete(ctx, buildID)
		if errors.Is(lockErr, pgx.ErrNoRows) {
			return nil
		}
		if lockErr != nil {
			return fmt.Errorf("lock build: %w", lockErr)
		}
		if deletedAt != nil {
			return nil
		}
		rows, listErr := qtx.ListDeletableBuildImages(ctx, genDb.ListDeletableBuildImagesParams{
			Keep:      s.config.Retention,
			BuildID:   &buildID,
			MaxBuilds: 1,
		})
		if listErr != nil {
			return fmt.Errorf("recheck build image: %w", listErr)
		}
		if len(rows) == 0 {
			return nil
		}
		if markErr := qtx.StartBuildImageDeletion(ctx, buildID); markErr != nil {
			return fmt.Errorf("reserve image deletion: %w", markErr)
		}
		marked = &rows[0]
		return nil
	})
	if err != nil || marked == nil {
		return false, err
	}
	path, err := imagepath.Path(s.config.RegistryHost, marked.ImageRepository)
	if err != nil {
		return false, err
	}
	if marked.CacheDigest != nil && *marked.CacheDigest != marked.ImageDigest {
		result, cacheErr := s.deleteUnusedManifest(ctx, marked.ResourceID, path, *marked.CacheDigest)
		if cacheErr != nil {
			return false, fmt.Errorf("delete cache: %w", cacheErr)
		}
		if result == manifestDeferred {
			return false, nil
		}
	}
	result, imageErr := s.deleteUnusedManifest(ctx, marked.ResourceID, path, marked.ImageDigest)
	if imageErr != nil {
		return false, fmt.Errorf("delete image: %w", imageErr)
	}
	if result == manifestDeferred {
		return false, nil
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		qtx := genDb.New(tx)
		if _, markErr := qtx.MarkBuildImageDeleted(ctx, buildID); markErr != nil {
			return fmt.Errorf("mark image deleted: %w", markErr)
		}
		return audit.RecordSystem(ctx, qtx, audit.Action{
			Name:       audit.BuildImageDeleted,
			ResourceID: new(marked.ResourceID),
			Target:     audit.Target{Type: events.SubjectBuild, ID: new(buildID)},
			Data:       map[string]any{events.FieldImageDigest: marked.ImageDigest},
		})
	})
	return err == nil, err
}

type manifestDeleteResult int

const (
	manifestKept manifestDeleteResult = iota
	manifestDeleted
	manifestDeferred
)

// deleteUnusedManifest deletes the manifest if no build of the resource uses it.
// While the resource has an unfinished build, nothing is deleted, because that build may need the manifest.
func (s *ImageSweeper) deleteUnusedManifest(
	ctx context.Context,
	resourceID uuid.UUID,
	path, digest string,
) (manifestDeleteResult, error) {
	live, err := s.queries.IsBuildDigestLive(ctx, genDb.IsBuildDigestLiveParams{ResourceID: resourceID, Digest: digest})
	if err != nil {
		return manifestKept, fmt.Errorf("check digest use: %w", err)
	}
	if live.Building {
		return manifestDeferred, nil
	}
	if live.InUse {
		return manifestKept, nil
	}
	// A build that starts after the check can push the same manifest. The deadline keeps that gap short.
	deleteCtx, cancel := contextcause.WithTimeout(ctx, manifestDeleteTimeout, "registry manifest deletion")
	defer cancel()
	if err := s.registry.DeleteManifest(deleteCtx, path, digest); err != nil {
		return manifestKept, err
	}
	return manifestDeleted, nil
}

// sweepRepositories purges the repositories of deleted resources and deletes stale tags, a page at a time.
func (s *ImageSweeper) sweepRepositories(
	ctx context.Context,
	failures *registryFailures,
	result *ImageSweepResult,
) error {
	tagBudget := s.config.TagBatch
	after := ""
	for {
		repos, err := s.registry.Repositories(ctx, after, s.config.RepositoryBatch)
		if err != nil {
			return fmt.Errorf("list repositories: %w", err)
		}
		if err := s.sweepRepositoryPage(ctx, repos, &tagBudget, failures, result); err != nil {
			return err
		}
		if len(repos) < s.config.RepositoryBatch {
			return nil
		}
		after = repos[len(repos)-1]
	}
}

func (s *ImageSweeper) sweepRepositoryPage(
	ctx context.Context,
	repos []string,
	tagBudget *int,
	failures *registryFailures,
	result *ImageSweepResult,
) error {
	byResource := map[uuid.UUID][]string{}
	var ids []uuid.UUID
	for _, repo := range repos {
		resourceID, ok := imagepath.ParseResource(s.config.RegistryPrefix, repo)
		if !ok {
			continue
		}
		if _, seen := byResource[resourceID]; !seen {
			ids = append(ids, resourceID)
		}
		byResource[resourceID] = append(byResource[resourceID], repo)
	}
	if len(ids) == 0 {
		return nil
	}
	existing, err := s.queries.ListExistingResourceIDs(ctx, ids)
	if err != nil {
		return fmt.Errorf("list existing resources: %w", err)
	}
	live := map[uuid.UUID][]string{}
	for _, id := range existing {
		live[id] = byResource[id]
		delete(byResource, id)
	}

	for _, paths := range byResource {
		for _, path := range paths {
			n, purgeErr := s.purgeRepository(ctx, path)
			result.OrphanManifests += n
			if purgeErr != nil {
				slog.WarnContext(ctx, "failed to purge orphaned repository", "repository", path, "error", purgeErr)
				if stopErr := failures.add(purgeErr); stopErr != nil {
					return stopErr
				}
				continue
			}
			*failures = 0
			if n > 0 {
				result.OrphanRepositories++
			}
		}
	}

	stale, err := s.deleteStaleTags(ctx, live, tagBudget, failures)
	result.StaleTags += stale
	return err
}

func (s *ImageSweeper) purgeRepository(ctx context.Context, path string) (int, error) {
	tags, err := s.registry.Tags(ctx, path)
	if err != nil {
		return 0, err
	}
	deleted := map[string]struct{}{}
	for _, tag := range tags {
		digest, digestErr := s.registry.TagDigest(ctx, path, tag)
		if errors.Is(digestErr, registryclient.ErrTagNotFound) {
			continue
		}
		if digestErr != nil {
			return len(deleted), digestErr
		}
		if _, done := deleted[digest]; done {
			continue
		}
		if deleteErr := s.registry.DeleteManifest(ctx, path, digest); deleteErr != nil {
			return len(deleted), deleteErr
		}
		deleted[digest] = struct{}{}
	}
	return len(deleted), nil
}

type buildTag struct {
	path       string
	tag        string
	buildID    uuid.UUID
	resourceID uuid.UUID
}

func parseBuildTag(tag string) (uuid.UUID, bool) {
	rawID, ok := strings.CutPrefix(tag, locoControllerV1.BuildCacheTagPrefix)
	if !ok {
		rawID, ok = strings.CutPrefix(tag, locoControllerV1.BuildImageTagPrefix)
	}
	if !ok {
		return uuid.UUID{}, false
	}
	id, err := uuid.Parse(rawID)
	if err != nil {
		return uuid.UUID{}, false
	}
	return id, true
}

func (s *ImageSweeper) listBuildTags(
	ctx context.Context,
	live map[uuid.UUID][]string,
	failures *registryFailures,
) ([]buildTag, error) {
	var tags []buildTag
	for resourceID, paths := range live {
		for _, path := range paths {
			names, err := s.registry.Tags(ctx, path)
			if err != nil {
				slog.WarnContext(ctx, "failed to list build tags", "repository", path, "error", err)
				if stopErr := failures.add(err); stopErr != nil {
					return nil, stopErr
				}
				continue
			}
			*failures = 0
			for _, name := range names {
				buildID, ok := parseBuildTag(name)
				if !ok {
					continue
				}
				tags = append(tags, buildTag{path: path, tag: name, buildID: buildID, resourceID: resourceID})
			}
		}
	}
	return tags, nil
}

func (s *ImageSweeper) deleteStaleTags(
	ctx context.Context,
	live map[uuid.UUID][]string,
	budget *int,
	failures *registryFailures,
) (int, error) {
	if *budget == 0 {
		return 0, nil
	}
	tags, err := s.listBuildTags(ctx, live, failures)
	if err != nil || len(tags) == 0 {
		return 0, err
	}
	buildIDs := make([]uuid.UUID, 0, len(tags))
	for _, tag := range tags {
		buildIDs = append(buildIDs, tag.buildID)
	}
	states, err := s.queries.ListBuildTagStates(ctx, buildIDs)
	if err != nil {
		return 0, fmt.Errorf("list build states: %w", err)
	}
	byID := make(map[uuid.UUID]genDb.ListBuildTagStatesRow, len(states))
	for _, state := range states {
		byID[state.ID] = state
	}

	now := s.now()
	cutoff := now.Add(-s.config.TagMinAge)
	deleted := 0
	for _, tag := range tags {
		if ctx.Err() != nil {
			return deleted, context.Cause(ctx)
		}
		if *budget == 0 {
			break
		}
		state, found := byID[tag.buildID]
		if !tagExpired(tag, state, found, cutoff) {
			continue
		}
		removed, deleteErr := s.deleteTag(ctx, tag)
		if deleteErr != nil {
			slog.WarnContext(ctx, "failed to delete stale build tag",
				"repository", tag.path,
				"tag", tag.tag,
				"error", deleteErr,
			)
			if stopErr := failures.add(deleteErr); stopErr != nil {
				return deleted, stopErr
			}
			continue
		}
		if removed {
			*failures = 0
			*budget--
			deleted++
		}
	}
	return deleted, nil
}

func tagExpired(tag buildTag, state genDb.ListBuildTagStatesRow, found bool, cutoff time.Time) bool {
	if !found {
		if tag.buildID.Version() != uuidVersionTimeOrdered {
			return false
		}
		sec, nsec := tag.buildID.Time().UnixTime()
		created := time.Unix(sec, nsec)
		return created.Before(cutoff)
	}
	if state.ResourceID != tag.resourceID || state.FinishedAt == nil {
		return false
	}
	switch state.Status {
	case genDb.BuildStatusSucceeded:
		return state.ImageDeletedAt != nil
	case genDb.BuildStatusFailed:
		return state.FinishedAt.Before(cutoff)
	case genDb.BuildStatusCanceled:
		return state.FinishedAt.Before(cutoff)
	default:
		return false
	}
}

func (s *ImageSweeper) deleteTag(ctx context.Context, tag buildTag) (bool, error) {
	digest, err := s.registry.TagDigest(ctx, tag.path, tag.tag)
	if errors.Is(err, registryclient.ErrTagNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	result, err := s.deleteUnusedManifest(ctx, tag.resourceID, tag.path, digest)
	return result == manifestDeleted, err
}

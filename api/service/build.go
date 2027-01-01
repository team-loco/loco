package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/buildsource"
	"github.com/team-loco/loco/api/pkg/githubapp"
	"github.com/team-loco/loco/api/pkg/imagepath"
	"github.com/team-loco/loco/api/pkg/sourcebucket"
	"github.com/team-loco/loco/api/pkg/tracing"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	"github.com/team-loco/loco/internal/clip"
	"github.com/team-loco/loco/internal/rpcerr"
	"github.com/team-loco/loco/internal/workloadplatform"
)

const (
	buildSourceTypeUpload = "upload"
	defaultBuildContext   = "."
	// maxGitCommitMessageRunes bounds the stored subject line; longer ones are clipped
	// rather than refused, so commit metadata never fails a build.
	maxGitCommitMessageRunes = 4096
)

var (
	ErrBuildNotFound    = rpcerr.NewCoded(connect.CodeNotFound, "build not found")
	ErrBuildsNotEnabled = errors.New(
		"builds are not enabled on this server: the source bucket and registry are not configured",
	)
	errBuildNotQueueable  = rpcerr.NewCoded(connect.CodeFailedPrecondition, "build is no longer awaiting upload")
	errBuildNotCancelable = rpcerr.NewCoded(connect.CodeFailedPrecondition, "build has already finished")
	errBuildSuperseded    = errors.New("superseded by build")
	errSourceNotUploaded  = errors.New("the source has not been uploaded")
	errNotUploadBuild     = rpcerr.NewCoded(
		connect.CodeFailedPrecondition, "the API downloads this build's source; it takes no upload",
	)
	errNoBuildCluster = errors.New(
		"no cluster in this install accepts builds: requires a healthy cluster with a recent heartbeat",
	)
)

type SourceBucket interface {
	PresignPut(ctx context.Context, key string, size int64, ttl time.Duration) (string, error)
	PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error)
	Put(ctx context.Context, key string, body io.Reader, size int64) error
	ObjectSize(ctx context.Context, key string) (int64, error)
	Delete(ctx context.Context, key string) error
	List(ctx context.Context, prefix, startAfter string, limit int32) ([]sourcebucket.Object, bool, error)
}

type BuildConfig struct {
	TargetPlatform     workloadplatform.Platform
	ClusterSilentAfter time.Duration
	RegistryHost       string
	RegistryPrefix     string
	SourceMaxBytes     int64
	// SourceMaxContextBytes and SourceMaxContextFiles bound a downloaded source's extracted size and entries.
	SourceMaxContextBytes int64
	SourceMaxContextFiles int
}

type BuildServer struct {
	buildRecorder

	db      *pgxpool.Pool
	queries genDb.Querier
	authz   *authz.Authorizer
	bucket  SourceBucket
	now     func() time.Time
	// github and jobs are nil on a server that does not build GitHub sources.
	github *githubapp.App
	jobs   *river.Client[pgx.Tx]
}

// GitHubBuilds is what building saved GitHub sources needs: the app that reads them and the
// River client that queues their downloads. Both are nil on a server without GitHub.
type GitHubBuilds struct {
	App  *githubapp.App
	Jobs *river.Client[pgx.Tx]
}

func NewBuildServer(
	db *pgxpool.Pool,
	queries genDb.Querier,
	bucket SourceBucket,
	config BuildConfig,
	counts *configv1.CountLimits,
	github GitHubBuilds,
) *BuildServer {
	return &BuildServer{
		config:  config,
		counts:  counts,
		db:      db,
		queries: queries,
		authz:   authz.New(queries),
		bucket:  bucket,
		now:     time.Now,
		github:  github.App,
		jobs:    github.Jobs,
	}
}

func (s *BuildServer) enabled() bool {
	return s.bucket != nil && s.config.RegistryHost != ""
}

func buildsUnavailable(reason error) *connect.Error {
	connectErr := rpcerr.New(connect.CodeFailedPrecondition, reason)
	return withDetail(connectErr, &buildv1.BuildsUnavailable{})
}

func (s *BuildServer) CreateBuild(
	ctx context.Context,
	req *buildv1.CreateBuildRequest,
) (*buildv1.CreateBuildResponse, error) {
	resource, err := s.buildableResource(ctx, req.GetResourceId())
	if err != nil {
		return nil, err
	}
	sourceSize := req.GetSourceSize()
	if sourceSize > s.config.SourceMaxBytes {
		tooLarge := fmt.Errorf("source is %d bytes, over the %d byte limit", sourceSize, s.config.SourceMaxBytes)
		return nil, connect.NewError(connect.CodeInvalidArgument, publicSourceTooLarge).WithCause(tooLarge)
	}

	var originEnvironmentID *uuid.UUID
	if req.OriginEnvironmentId != nil {
		originID, originErr := parseID("origin_environment_id", req.GetOriginEnvironmentId())
		if originErr != nil {
			return nil, originErr
		}
		origin, originErr := s.queries.GetEnvironmentByID(ctx, originID)
		if errors.Is(originErr, pgx.ErrNoRows) || (originErr == nil && origin.WorkspaceID != resource.WorkspaceID) {
			return nil, ErrEnvironmentNotFound
		}
		if originErr != nil {
			return nil, fmt.Errorf("get build origin: %w", originErr)
		}
		originEnvironmentID = &originID
	}

	buildID := uuid.Must(uuid.NewV7())
	sourceKey := buildsource.Key(buildID)

	issuedAt := s.now()
	uploadURL, err := s.bucket.PresignPut(ctx, sourceKey, sourceSize, buildsource.UploadURLTTL)
	if err != nil {
		return nil, fmt.Errorf("presign source upload for build %s: %w", buildID, err)
	}

	var gitCommitMessage *string
	if req.GitCommitMessage != nil {
		gitCommitMessage = new(clip.Runes(req.GetGitCommitMessage(), maxGitCommitMessageRunes))
	}
	buildContext := req.GetContext()
	if buildContext == "" {
		buildContext = defaultBuildContext
	}
	createErr := withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		return s.insertBuild(ctx, qtx, resource, genDb.CreateBuildParams{
			ID:                  buildID,
			OriginEnvironmentID: originEnvironmentID,
			SourceType:          buildSourceTypeUpload,
			SourceKey:           sourceKey,
			SourceSize:          sourceSize,
			DockerfilePath:      req.DockerfilePath,
			Context:             buildContext,
			GitCommit:           req.GitCommit,
			GitBranch:           req.GitBranch,
			GitCommitMessage:    gitCommitMessage,
		})
	})
	if createErr != nil {
		return nil, createErr
	}

	expiresAt := issuedAt.Add(buildsource.UploadURLTTL)
	uploadExpiresAt := timestamppb.New(expiresAt)
	buildIDStr := buildID.String()
	return &buildv1.CreateBuildResponse{
		BuildId:         buildIDStr,
		UploadUrl:       uploadURL,
		UploadExpiresAt: uploadExpiresAt,
	}, nil
}

// buildableResource returns the resource once the caller may build it and a cluster accepts builds.
func (s *BuildServer) buildableResource(ctx context.Context, rawResourceID string) (genDb.Resource, error) {
	if !s.enabled() {
		return genDb.Resource{}, buildsUnavailable(ErrBuildsNotEnabled)
	}
	resourceID, err := parseID("resource_id", rawResourceID)
	if err != nil {
		return genDb.Resource{}, err
	}
	if err = authorize(ctx, s.authz, actions.CreateBuild, resourceID); err != nil {
		return genDb.Resource{}, err
	}
	if _, err = s.buildCluster(ctx); err != nil {
		return genDb.Resource{}, err
	}
	resource, err := s.queries.GetResourceByID(ctx, resourceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return genDb.Resource{}, ErrResourceNotFound
	}
	if err != nil {
		return genDb.Resource{}, fmt.Errorf("get resource %s: %w", resourceID, err)
	}
	return resource, nil
}

// buildRecorder records requested builds: the installation's build settings and the organization limits.
type buildRecorder struct {
	config BuildConfig
	counts *configv1.CountLimits
}

// insertBuild records a requested build of the resource with its image repository, platform and
// requesting audit record, and prunes the resource's build history.
func (s buildRecorder) insertBuild(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	params genDb.CreateBuildParams,
) error {
	params.ResourceID = resource.ID
	params.ImageRepository = imagepath.Repository(
		s.config.RegistryHost, s.config.RegistryPrefix, resource.WorkspaceID, resource.ID,
	)
	params.Platform = string(s.config.TargetPlatform)
	params.RequestedByAuditID = uuid.Must(uuid.NewV7())
	params.Traceparent = tracing.Origin(ctx)
	if _, err := qtx.CreateBuild(ctx, params); err != nil {
		return fmt.Errorf("create build: %w", err)
	}
	if err := s.pruneBuildHistory(ctx, qtx, resource); err != nil {
		return err
	}
	data := withPushData(ctx, map[string]any{
		events.FieldResourceID: resource.ID.String(),
		events.FieldSourceSize: params.SourceSize,
	})
	if err := events.Observe(ctx, qtx, events.Observation{
		Type:          events.BuildCreated,
		EnvironmentID: params.OriginEnvironmentID,
		WorkspaceID:   new(resource.WorkspaceID),
		ResourceID:    new(resource.ID),
		SubjectType:   events.SubjectBuild,
		SubjectID:     new(params.ID),
		Data:          data,
	}); err != nil {
		return err
	}
	return audit.Record(ctx, qtx, audit.Action{
		ID:            params.RequestedByAuditID,
		Name:          audit.BuildRequested,
		EnvironmentID: params.OriginEnvironmentID,
		WorkspaceID:   new(resource.WorkspaceID),
		ResourceID:    new(resource.ID),
		Target:        audit.Target{Type: events.SubjectBuild, ID: new(params.ID)},
		Data:          data,
	})
}

func (s buildRecorder) pruneBuildHistory(ctx context.Context, qtx *genDb.Queries, resource genDb.Resource) error {
	orgID, err := qtx.GetOrganizationIDByWorkspaceID(ctx, resource.WorkspaceID)
	if err != nil {
		return fmt.Errorf("get workspace organization: %w", err)
	}
	effective, err := limits.ForOrg(ctx, qtx, s.counts, orgID)
	if err != nil {
		return err
	}
	keep, err := limits.BuildHistory.Get(effective)
	if err != nil {
		return err
	}
	pruned, err := qtx.PruneBuildHistory(ctx, genDb.PruneBuildHistoryParams{
		ResourceID: resource.ID,
		Keep:       keep,
	})
	if err != nil {
		return fmt.Errorf("prune build history: %w", err)
	}
	if pruned == 0 {
		return nil
	}
	slog.InfoContext(ctx, "pruned build history", "resourceId", resource.ID, "deleted", pruned)
	return audit.RecordSystem(ctx, qtx, audit.Action{
		Name:        audit.BuildHistoryPruned,
		OrgID:       new(orgID),
		WorkspaceID: new(resource.WorkspaceID),
		Target:      audit.Target{Type: events.SubjectResource, ID: new(resource.ID), Name: resource.Name},
		Data:        map[string]any{events.FieldDeleted: pruned, events.FieldKeep: keep},
	})
}

func (s *BuildServer) StartBuild(
	ctx context.Context,
	req *buildv1.StartBuildRequest,
) (*buildv1.StartBuildResponse, error) {
	if !s.enabled() {
		return nil, buildsUnavailable(ErrBuildsNotEnabled)
	}

	rawBuildID := req.GetBuildId()
	build, err := s.getBuild(ctx, rawBuildID)
	if err != nil {
		return nil, err
	}

	if authErr := authorize(ctx, s.authz, actions.CreateBuild, build.ResourceID); authErr != nil {
		return nil, authErr
	}

	if build.Platform != string(s.config.TargetPlatform) {
		return nil, rpcerr.New(
			connect.CodeFailedPrecondition,
			fmt.Errorf(
				"build targets %s; this installation requires %s; create a new build",
				build.Platform,
				s.config.TargetPlatform,
			),
		)
	}
	if build.SourceType != buildSourceTypeUpload {
		return nil, errNotUploadBuild
	}
	if build.Status == genDb.BuildStatusCanceled {
		return nil, connect.NewError(connect.CodeFailedPrecondition, build.Message)
	}
	if build.Status != genDb.BuildStatusAwaitingUpload {
		notAwaiting := fmt.Errorf("build is %s, not awaiting upload", build.Status)
		return nil, rpcerr.New(connect.CodeFailedPrecondition, notAwaiting)
	}

	size, err := s.bucket.ObjectSize(ctx, build.SourceKey)
	if errors.Is(err, sourcebucket.ErrObjectNotFound) {
		return nil, rpcerr.New(connect.CodeFailedPrecondition, errSourceNotUploaded)
	}
	if err != nil {
		return nil, fmt.Errorf("check the uploaded source of build %s: %w", build.ID, err)
	}
	if size != build.SourceSize {
		mismatch := fmt.Errorf("the uploaded source is %d bytes, expected %d", size, build.SourceSize)
		return nil, rpcerr.New(connect.CodeFailedPrecondition, mismatch)
	}

	if err = s.queueUploadedBuild(ctx, s.db, s.queries, s.bucket, build); err != nil {
		return nil, err
	}

	queued, err := s.getBuild(ctx, rawBuildID)
	if err != nil {
		return nil, err
	}
	queuedProto, err := s.buildProto(ctx, queued)
	if err != nil {
		return nil, err
	}
	return &buildv1.StartBuildResponse{Build: queuedProto}, nil
}

func (s *BuildServer) buildCluster(ctx context.Context) (uuid.UUID, error) {
	return buildCluster(ctx, s.queries, s.config, string(s.config.TargetPlatform))
}

// buildCluster picks the cluster a new build of the platform runs on.
func buildCluster(
	ctx context.Context,
	queries genDb.Querier,
	config BuildConfig,
	platform string,
) (uuid.UUID, error) {
	clusterID, err := queries.GetBuildCluster(
		ctx,
		genDb.GetBuildClusterParams{
			SilentAfterSeconds: config.ClusterSilentAfter.Seconds(),
			Platform:           platform,
		},
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.UUID{}, buildsUnavailable(fmt.Errorf("%w for %s", errNoBuildCluster, platform))
	}
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("get build cluster: %w", err)
	}
	return clusterID, nil
}

// queueUploadedBuild queues a build whose source is in the bucket, and deletes the sources of the
// older builds it supersedes. When the resource has a newer build in the environment, it cancels
// this one instead and returns errBuildSuperseded.
func (s buildRecorder) queueUploadedBuild(
	ctx context.Context,
	pool *pgxpool.Pool,
	queries genDb.Querier,
	bucket SourceBucket,
	build genDb.Build,
) error {
	newer, superseded, err := s.queueBuild(ctx, pool, build.ID, build.ResourceID)
	if err != nil {
		return fmt.Errorf("queue build %s: %w", build.ID, err)
	}
	if newer != nil {
		deleteBuildSources(ctx, queries, bucket, buildSource{id: build.ID, key: build.SourceKey})
		return rpcerr.New(connect.CodeFailedPrecondition, supersededBy(*newer))
	}
	deleteBuildSources(ctx, queries, bucket, superseded...)
	return nil
}

// supersededBy is errBuildSuperseded naming the newer build; its text is the superseded build's message.
func supersededBy(newer uuid.UUID) error {
	return fmt.Errorf("%w %s", errBuildSuperseded, newer)
}

// supersedeByNewer cancels the build when the resource has a newer one in the environment, and
// returns that build's ID. The caller holds the resource's lock.
func supersedeByNewer(ctx context.Context, qtx *genDb.Queries, build genDb.Build) (*uuid.UUID, error) {
	newer, err := qtx.GetNewerBuild(ctx, genDb.GetNewerBuildParams{
		ResourceID: build.ResourceID, OriginEnvironmentID: build.OriginEnvironmentID,
		CreatedAt: build.CreatedAt, ID: build.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("look for a newer build: %w", err)
	}
	canceledBy := uuid.Must(uuid.NewV7())
	_, err = cancelBuildTx(ctx, qtx, build.ID, build.ResourceID, canceledBy, supersededBy(newer).Error())
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errBuildNotQueueable
	}
	if err != nil {
		return nil, fmt.Errorf("cancel superseded build %s: %w", build.ID, err)
	}
	return &newer, audit.RecordSystem(ctx, qtx, audit.Action{
		ID:            canceledBy,
		Name:          audit.BuildCancelRequested,
		ResourceID:    new(build.ResourceID),
		EnvironmentID: build.OriginEnvironmentID,
		Target:        audit.Target{Type: events.SubjectBuild, ID: new(build.ID)},
		Data:          map[string]any{events.FieldSupersededBy: newer.String()},
	})
}

// queueBuild queues the build, cancels the older ones and starts it if its turn has come, or
// cancels the build and returns the newer one that supersedes it.
func (s buildRecorder) queueBuild(
	ctx context.Context,
	pool *pgxpool.Pool,
	buildID, resourceID uuid.UUID,
) (*uuid.UUID, []buildSource, error) {
	var newer *uuid.UUID
	var supersededSources []buildSource
	err := withTx(ctx, pool, func(qtx *genDb.Queries) error {
		newer, supersededSources = nil, nil
		if activeErr := ensureOrganizationActive(ctx, qtx, resourceID); activeErr != nil {
			return activeErr
		}
		owner, ownerErr := qtx.GetWorkspaceOrganizationIDByResourceID(ctx, resourceID)
		if ownerErr != nil {
			return fmt.Errorf("get resource organization: %w", ownerErr)
		}
		if lockErr := lockOrgBuilds(ctx, qtx, owner.OrgID); lockErr != nil {
			return lockErr
		}
		if lockErr := lockResource(ctx, qtx, resourceID); lockErr != nil {
			return lockErr
		}

		build, getErr := qtx.GetBuildByID(ctx, buildID)
		if getErr != nil {
			return fmt.Errorf("read queued build target: %w", getErr)
		}
		var supersedeErr error
		if newer, supersedeErr = supersedeByNewer(ctx, qtx, build); supersedeErr != nil || newer != nil {
			return supersedeErr
		}
		if _, clusterErr := buildCluster(ctx, qtx, s.config, build.Platform); clusterErr != nil {
			return clusterErr
		}
		superseded, cancelErr := qtx.CancelOlderActiveBuilds(ctx, genDb.CancelOlderActiveBuildsParams{
			Message:             supersededBy(buildID).Error(),
			ResourceID:          resourceID,
			OriginEnvironmentID: build.OriginEnvironmentID,
			CreatedAt:           build.CreatedAt,
			ID:                  buildID,
		})
		if cancelErr != nil {
			return fmt.Errorf("cancel superseded builds: %w", cancelErr)
		}
		var clusters []uuid.UUID
		for _, row := range superseded {
			if err := FinishBuildDeployments(ctx, qtx, row.ID); err != nil {
				return err
			}
			if err := audit.RecordSystem(ctx, qtx, audit.Action{
				ID:            row.CanceledByAuditID,
				Name:          audit.BuildCancelRequested,
				ResourceID:    new(resourceID),
				EnvironmentID: row.OriginEnvironmentID,
				Target:        audit.Target{Type: events.SubjectBuild, ID: new(row.ID)},
				Data:          map[string]any{events.FieldSupersededBy: buildID.String()},
			}); err != nil {
				return err
			}
			supersededSources = append(supersededSources, buildSource{id: row.ID, key: row.SourceKey})
			if row.ClusterID != nil {
				clusters = append(clusters, *row.ClusterID)
			}
		}

		rows, queueErr := qtx.QueueBuild(ctx, genDb.QueueBuildParams{Message: buildQueuedMessage, ID: buildID})
		if queueErr != nil {
			return fmt.Errorf("queue build: %w", queueErr)
		}
		if rows == 0 {
			return errBuildNotQueueable
		}
		if notifyErr := notifyClusters(ctx, qtx, clusters); notifyErr != nil {
			return notifyErr
		}
		if build.SourceType == buildSourceTypeUpload {
			if auditErr := audit.Record(ctx, qtx, audit.Action{
				Name:          audit.BuildStartRequested,
				ResourceID:    new(resourceID),
				EnvironmentID: build.OriginEnvironmentID,
				Target:        audit.Target{Type: events.SubjectBuild, ID: new(buildID)},
			}); auditErr != nil {
				return auditErr
			}
		}
		if startErr := s.startWaitingBuilds(ctx, qtx, owner.OrgID, &buildID); startErr != nil {
			return startErr
		}
		return s.explainWaitingBuilds(ctx, qtx, &buildID)
	})
	if err != nil {
		return nil, nil, err
	}
	return newer, supersededSources, nil
}

type buildSource struct {
	id  uuid.UUID
	key string
}

func deleteBuildSources(ctx context.Context, queries genDb.Querier, bucket SourceBucket, sources ...buildSource) {
	if bucket == nil {
		return
	}
	for _, source := range sources {
		if err := buildsource.Delete(ctx, queries, bucket, source.id, source.key); err != nil {
			slog.WarnContext(ctx, "failed to delete build source", "buildId", source.id, "error", err)
		}
	}
}

func (s *BuildServer) GetBuild(
	ctx context.Context,
	req *buildv1.GetBuildRequest,
) (*buildv1.GetBuildResponse, error) {
	rawBuildID := req.GetBuildId()
	build, err := s.getBuild(ctx, rawBuildID)
	if err != nil {
		return nil, err
	}

	if authErr := authorize(ctx, s.authz, actions.GetBuild, build.ResourceID); authErr != nil {
		return nil, authErr
	}

	buildProto, err := s.buildProto(ctx, build)
	if err != nil {
		return nil, err
	}
	return &buildv1.GetBuildResponse{Build: buildProto}, nil
}

// ListBuilds lists the builds of a resource, or those of a workspace environment the caller can read.
func (s *BuildServer) ListBuilds(
	ctx context.Context,
	req *buildv1.ListBuildsRequest,
) (*buildv1.ListBuildsResponse, error) {
	cursor, cursorErr := decodePositionCursor(req.GetPageToken())
	if cursorErr != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidPageToken).WithCause(cursorErr)
	}

	var originEnvironmentID *uuid.UUID
	if req.OriginEnvironmentId != nil {
		originID, originErr := parseID("origin_environment_id", req.GetOriginEnvironmentId())
		if originErr != nil {
			return nil, originErr
		}
		originEnvironmentID = &originID
	}

	if req.GetWorkspaceId() != "" {
		return s.listEnvironmentBuilds(ctx, req, *originEnvironmentID, cursor)
	}
	return s.listResourceBuilds(ctx, req, originEnvironmentID, cursor)
}

func (s *BuildServer) listResourceBuilds(
	ctx context.Context,
	req *buildv1.ListBuildsRequest,
	originEnvironmentID *uuid.UUID,
	cursor positionCursor,
) (*buildv1.ListBuildsResponse, error) {
	resourceID, err := parseID("resource_id", req.GetResourceId())
	if err != nil {
		return nil, err
	}

	if authErr := authorize(ctx, s.authz, actions.ListBuilds, resourceID); authErr != nil {
		return nil, authErr
	}

	pageSize := normalizePageSize(req.GetPageSize())
	statuses := buildStatusNames(req.GetStatuses())
	rows, err := s.queries.ListBuildsForResource(ctx, genDb.ListBuildsForResourceParams{
		ResourceID:          resourceID,
		OriginEnvironmentID: originEnvironmentID,
		Statuses:            statuses,
		Limit:               pageSize + 1,
		PageToken:           cursor.ID,
		PageCreatedAt:       cursor.CreatedAt,
	})
	if err != nil {
		return nil, fmt.Errorf("list builds of resource %s: %w", resourceID, err)
	}

	total, err := totalCount(ctx, req.GetIncludeTotalCount(), func(ctx context.Context, limit int32) (int64, error) {
		return s.queries.CountBuildsForResource(ctx, genDb.CountBuildsForResourceParams{
			ResourceID: resourceID, OriginEnvironmentID: originEnvironmentID, Statuses: statuses, Limit: limit,
		})
	})
	if err != nil {
		return nil, fmt.Errorf("count builds of resource %s: %w", resourceID, err)
	}

	return s.buildPage(ctx, rows, pageSize, total)
}

// listEnvironmentBuilds grants access as ListDeployments does for a workspace environment: the
// queries keep the resources the caller can read, so the request itself is never denied for them.
func (s *BuildServer) listEnvironmentBuilds(
	ctx context.Context,
	req *buildv1.ListBuildsRequest,
	environmentID uuid.UUID,
	cursor positionCursor,
) (*buildv1.ListBuildsResponse, error) {
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	workspaceID, err := parseID("workspace_id", req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	filterResourceIDs, err := parseIDs("resource_ids", req.GetResourceIds())
	if err != nil {
		return nil, err
	}

	readable := s.authz.ReadableEntities(p.Scopes)
	systemRead, err := systemReach(ctx, s.authz, p, actions.New(actions.ListResources, workspaceID))
	if err != nil {
		return nil, err
	}

	pageSize := normalizePageSize(req.GetPageSize())
	statuses := buildStatusNames(req.GetStatuses())
	queries := genDb.New(plannedPerCall{s.db})
	rows, err := queries.ListEnvironmentBuilds(ctx, genDb.ListEnvironmentBuildsParams{
		WorkspaceID:       workspaceID,
		EnvironmentID:     environmentID,
		SystemRead:        systemRead,
		OrganizationIds:   readable.Organizations,
		WorkspaceIds:      readable.Workspaces,
		ResourceIds:       readable.Resources,
		FilterResourceIds: filterResourceIDs,
		Statuses:          statuses,
		PageSize:          pageSize + 1,
		PageToken:         cursor.ID,
		PageCreatedAt:     cursor.CreatedAt,
	})
	if err != nil {
		return nil, fmt.Errorf("list builds of environment %s: %w", environmentID, err)
	}

	total, err := totalCount(ctx, req.GetIncludeTotalCount(), func(ctx context.Context, limit int32) (int64, error) {
		return queries.CountEnvironmentBuilds(ctx, genDb.CountEnvironmentBuildsParams{
			WorkspaceID: workspaceID, EnvironmentID: environmentID,
			SystemRead: systemRead, OrganizationIds: readable.Organizations,
			WorkspaceIds: readable.Workspaces, ResourceIds: readable.Resources,
			FilterResourceIds: filterResourceIDs, Statuses: statuses, RowLimit: limit,
		})
	})
	if err != nil {
		return nil, fmt.Errorf("count builds of environment %s: %w", environmentID, err)
	}

	return s.buildPage(ctx, rows, pageSize, total)
}

// plannedPerCall runs queries as unnamed statements, which PostgreSQL plans for their arguments. The
// generic plan of an environment's builds reads all of them for a caller who can read one resource,
// and that of its deployments reads all of them for every page.
type plannedPerCall struct{ genDb.DBTX }

func (p plannedPerCall) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return p.DBTX.Query(ctx, sql, append([]any{pgx.QueryExecModeCacheDescribe}, args...)...)
}

func (p plannedPerCall) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return p.DBTX.QueryRow(ctx, sql, append([]any{pgx.QueryExecModeCacheDescribe}, args...)...)
}

// buildPage answers with the first pageSize of rows, which hold one more row when a page follows.
func (s *BuildServer) buildPage(
	ctx context.Context,
	rows []genDb.Build,
	pageSize, total int32,
) (*buildv1.ListBuildsResponse, error) {
	rows, token := trimPage(rows, pageSize, func(b genDb.Build) (uuid.UUID, time.Time) { return b.ID, b.CreatedAt })
	builds, err := s.buildsProto(ctx, rows)
	if err != nil {
		return nil, err
	}
	return &buildv1.ListBuildsResponse{Builds: builds, NextPageToken: token, TotalCount: total}, nil
}

func (s *BuildServer) CancelBuild(
	ctx context.Context,
	req *buildv1.CancelBuildRequest,
) (*buildv1.CancelBuildResponse, error) {
	rawBuildID := req.GetBuildId()
	build, err := s.getBuild(ctx, rawBuildID)
	if err != nil {
		return nil, err
	}

	if authErr := authorize(ctx, s.authz, actions.CancelBuild, build.ResourceID); authErr != nil {
		return nil, authErr
	}

	if cancelErr := cancelBuild(ctx, s.db, s.queries, s.bucket, build.ID, build.ResourceID); cancelErr != nil {
		return nil, fmt.Errorf("cancel build %s: %w", build.ID, cancelErr)
	}

	canceled, err := s.getBuild(ctx, rawBuildID)
	if err != nil {
		return nil, err
	}
	canceledProto, err := s.buildProto(ctx, canceled)
	if err != nil {
		return nil, err
	}
	return &buildv1.CancelBuildResponse{Build: canceledProto}, nil
}

func cancelBuild(
	ctx context.Context,
	pool *pgxpool.Pool,
	queries genDb.Querier,
	bucket SourceBucket,
	buildID, resourceID uuid.UUID,
) error {
	var source buildSource
	err := withTx(ctx, pool, func(qtx *genDb.Queries) error {
		if lockErr := lockResource(ctx, qtx, resourceID); lockErr != nil {
			return lockErr
		}
		canceledBy := uuid.Must(uuid.NewV7())
		canceled, cancelErr := cancelBuildTx(ctx, qtx, buildID, resourceID, canceledBy, "canceled")
		if errors.Is(cancelErr, pgx.ErrNoRows) {
			return errBuildNotCancelable
		}
		if cancelErr != nil {
			return cancelErr
		}
		source = canceled
		return audit.Record(ctx, qtx, audit.Action{
			ID:         canceledBy,
			Name:       audit.BuildCancelRequested,
			ResourceID: new(resourceID),
			Target:     audit.Target{Type: events.SubjectBuild, ID: new(buildID)},
		})
	})
	if err != nil {
		return err
	}
	deleteBuildSources(ctx, queries, bucket, source)
	return nil
}

// cancelBuildTx cancels an unfinished build with message for the audit record canceledBy, settles the
// deployments waiting for it and tells its cluster; pgx.ErrNoRows means the build already finished.
func cancelBuildTx(
	ctx context.Context,
	qtx *genDb.Queries,
	buildID, resourceID, canceledBy uuid.UUID,
	message string,
) (buildSource, error) {
	row, err := qtx.CancelBuild(ctx, genDb.CancelBuildParams{
		Message: message, ID: buildID, CanceledByAuditID: canceledBy,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return buildSource{}, err
	}
	if err != nil {
		return buildSource{}, fmt.Errorf("cancel build: %w", err)
	}
	if finishErr := FinishBuildDeployments(ctx, qtx, row.ID); finishErr != nil {
		return buildSource{}, finishErr
	}
	if row.ClusterID != nil {
		if notifyErr := notifyCluster(ctx, qtx, *row.ClusterID); notifyErr != nil {
			return buildSource{}, notifyErr
		}
	}
	return buildSource{id: row.ID, key: row.SourceKey}, events.Observe(ctx, qtx, events.Observation{
		Type:          events.BuildCanceled,
		EnvironmentID: row.OriginEnvironmentID,
		ResourceID:    new(resourceID),
		SubjectType:   events.SubjectBuild,
		SubjectID:     new(buildID),
		Data:          map[string]any{events.FieldResourceID: resourceID.String()},
	})
}

func (s *BuildServer) getBuild(ctx context.Context, rawID string) (genDb.Build, error) {
	buildID, err := uuid.Parse(rawID)
	if err != nil {
		invalid := fmt.Errorf("invalid build_id: %w", err)
		return genDb.Build{}, connect.NewError(connect.CodeInvalidArgument, publicInvalidBuildID).WithCause(invalid)
	}
	build, err := s.queries.GetBuildByID(ctx, buildID)
	if errors.Is(err, pgx.ErrNoRows) {
		return genDb.Build{}, ErrBuildNotFound
	}
	if err != nil {
		return genDb.Build{}, fmt.Errorf("get build %s: %w", buildID, err)
	}
	return build, nil
}

var buildStatuses = map[genDb.BuildStatus]buildv1.BuildStatus{
	genDb.BuildStatusAwaitingUpload: buildv1.BuildStatus_BUILD_STATUS_AWAITING_UPLOAD,
	genDb.BuildStatusQueued:         buildv1.BuildStatus_BUILD_STATUS_QUEUED,
	genDb.BuildStatusRunning:        buildv1.BuildStatus_BUILD_STATUS_RUNNING,
	genDb.BuildStatusSucceeded:      buildv1.BuildStatus_BUILD_STATUS_SUCCEEDED,
	genDb.BuildStatusFailed:         buildv1.BuildStatus_BUILD_STATUS_FAILED,
	genDb.BuildStatusCanceled:       buildv1.BuildStatus_BUILD_STATUS_CANCELED,
}

func buildStatusNames(statuses []buildv1.BuildStatus) []string {
	var names []string
	for name, status := range buildStatuses {
		if slices.Contains(statuses, status) {
			names = append(names, string(name))
		}
	}
	return names
}

func (s *BuildServer) buildProto(ctx context.Context, b genDb.Build) (*buildv1.Build, error) {
	out, err := s.buildsProto(ctx, []genDb.Build{b})
	if err != nil {
		return nil, err
	}
	return out[0], nil
}

// buildsProto reads each build's resource name and the principals of the audit records that
// requested and canceled it.
func (s *BuildServer) buildsProto(ctx context.Context, rows []genDb.Build) ([]*buildv1.Build, error) {
	ids := make([]uuid.UUID, 0, len(rows))
	resourceIDs := make([]uuid.UUID, 0, len(rows))
	for _, b := range rows {
		resourceIDs = append(resourceIDs, b.ResourceID)
		ids = append(ids, b.RequestedByAuditID)
		if b.CanceledByAuditID != nil {
			ids = append(ids, *b.CanceledByAuditID)
		}
	}
	principals, err := s.queries.ListAuditPrincipals(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list build principals: %w", err)
	}
	snapshots := make(map[uuid.UUID]*auditv1.PrincipalSnapshot, len(principals))
	for _, p := range principals {
		if snapshots[p.ID], err = principalSnapshot(p.Principal); err != nil {
			return nil, err
		}
	}
	resources, err := s.queries.ListResourcesByIDs(ctx, resourceIDs)
	if err != nil {
		return nil, fmt.Errorf("list build resources: %w", err)
	}
	names := make(map[uuid.UUID]string, len(resources))
	for _, resource := range resources {
		names[resource.ID] = resource.Name
	}
	out := make([]*buildv1.Build, len(rows))
	for i, b := range rows {
		out[i] = buildToProto(b)
		out[i].ResourceName = names[b.ResourceID]
		out[i].RequestedBy = snapshots[b.RequestedByAuditID]
		if b.CanceledByAuditID != nil {
			out[i].CanceledBy = snapshots[*b.CanceledByAuditID]
		}
	}
	return out, nil
}

func buildToProto(b genDb.Build) *buildv1.Build {
	id := b.ID.String()
	resourceID := b.ResourceID.String()
	status := buildStatuses[b.Status]
	createdAt := timestamppb.New(b.CreatedAt)
	startedAt := optionalTimestamp(b.StartedAt)
	finishedAt := optionalTimestamp(b.FinishedAt)

	out := &buildv1.Build{
		Platform:               b.Platform,
		Id:                     id,
		ResourceId:             resourceID,
		Status:                 status,
		SourceType:             b.SourceType,
		SourceKey:              b.SourceKey,
		SourceSize:             b.SourceSize,
		DockerfilePath:         b.DockerfilePath,
		Context:                b.Context,
		Stage:                  b.Stage,
		ImageRepository:        b.ImageRepository,
		ImageDigest:            b.ImageDigest,
		Message:                b.Message,
		CreatedAt:              createdAt,
		StartedAt:              startedAt,
		FinishedAt:             finishedAt,
		ImageDeletedAt:         optionalTimestamp(b.ImageDeletedAt),
		ImageDeletionStartedAt: optionalTimestamp(b.ImageDeletionStartedAt),
		GitCommit:              b.GitCommit,
		GitBranch:              b.GitBranch,
		GitCommitMessage:       b.GitCommitMessage,
		GitRepository:          b.GitRepository,
		StartCommand:           b.StartCommand,
	}
	if b.OriginEnvironmentID != nil {
		originID := b.OriginEnvironmentID.String()
		out.OriginEnvironmentId = &originID
	}
	if b.ClusterID != nil {
		clusterID := b.ClusterID.String()
		out.ClusterId = &clusterID
	}
	return out
}

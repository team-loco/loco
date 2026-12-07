package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/buildsource"
	"github.com/team-loco/loco/api/pkg/githubapp"
	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	"github.com/team-loco/loco/internal/clip"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/rpcerr"
)

const (
	buildSourceTypeGitHub = "github"
	// gitHubSourceUnstored replaces a bucket error, which can name internal hosts, on a failed build.
	gitHubSourceUnstored   = "could not store the downloaded source; build again"
	sourceDownloadTimedOut = "downloading the source from GitHub took too long; build again"
)

var errNoGitHubSource = rpcerr.NewCoded(
	connect.CodeFailedPrecondition, "the service has no saved GitHub source in this environment",
)

// EnableGitHubBuilds lets CreateGitHubBuild read saved sources through app and queue their downloads on jobs.
func (s *BuildServer) EnableGitHubBuilds(app *githubapp.App, jobs *river.Client[pgx.Tx]) {
	s.github = app
	s.jobs = jobs
}

func (s *BuildServer) CreateGitHubBuild(
	ctx context.Context,
	req *buildv1.CreateGitHubBuildRequest,
) (*buildv1.CreateGitHubBuildResponse, error) {
	if !s.enabled() {
		return nil, buildsUnavailable(ErrBuildsNotEnabled)
	}
	if s.github == nil {
		return nil, gitHubUnavailable()
	}
	resourceID, err := parseID("resource_id", req.GetResourceId())
	if err != nil {
		return nil, err
	}
	environmentID, err := parseID("environment_id", req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	if err = authorize(ctx, s.authz, actions.CreateBuild, resourceID); err != nil {
		return nil, err
	}
	if _, err = s.buildCluster(ctx); err != nil {
		return nil, err
	}
	resource, err := s.queries.GetResourceByID(ctx, resourceID)
	if err != nil {
		return nil, fmt.Errorf("get resource %s: %w", resourceID, err)
	}
	source, err := s.queries.GetGitHubSource(ctx, genDb.GetGitHubSourceParams{
		ResourceID: resourceID, EnvironmentID: environmentID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoGitHubSource
	}
	if err != nil {
		return nil, fmt.Errorf("get GitHub source: %w", err)
	}
	commit, err := s.github.Branch(ctx, source.InstallationID, source.Repository, source.Branch)
	if err != nil {
		return nil, gitHubCallError(err)
	}

	buildID := uuid.Must(uuid.NewV7())
	subject, _, _ := strings.Cut(commit.Message, "\n")
	err = inTx(ctx, s.db, func(tx pgx.Tx) error {
		if insertErr := s.insertBuild(ctx, genDb.New(tx), resource, genDb.CreateBuildParams{
			ID:                  buildID,
			OriginEnvironmentID: &environmentID,
			SourceType:          buildSourceTypeGitHub,
			SourceKey:           buildsource.Key(buildID),
			DockerfilePath:      source.DockerfilePath,
			Context:             source.Folder,
			GitCommit:           &commit.SHA,
			GitBranch:           &source.Branch,
			GitCommitMessage:    new(clip.Runes(subject, maxGitCommitMessageRunes)),
			GitRepository:       &source.Repository,
		}); insertErr != nil {
			return insertErr
		}
		args := GitHubSourceArgs{BuildID: buildID, InstallationID: source.InstallationID}
		if _, insertErr := s.jobs.InsertTx(ctx, tx, args, &river.InsertOpts{MaxAttempts: 1}); insertErr != nil {
			return fmt.Errorf("queue the GitHub source download: %w", insertErr)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	build, err := s.getBuild(ctx, buildID.String())
	if err != nil {
		return nil, err
	}
	built, err := s.buildProto(ctx, build)
	if err != nil {
		return nil, err
	}
	return &buildv1.CreateGitHubBuildResponse{Build: built}, nil
}

// GitHubSourceArgs names the build whose commit a job downloads, and the installation it reads through.
type GitHubSourceArgs struct {
	BuildID        uuid.UUID `json:"build_id"`
	InstallationID int64     `json:"installation_id"`
}

func (GitHubSourceArgs) Kind() string { return "github_build_source" }

// GitHubSourceWorker downloads a GitHub build's commit into the source bucket and queues the build,
// as StartBuild queues an uploaded one. A failed download fails the build; the job does not retry.
type GitHubSourceWorker struct {
	river.WorkerDefaults[GitHubSourceArgs]

	db      *pgxpool.Pool
	queries genDb.Querier
	app     *githubapp.App
	bucket  SourceBucket
	config  BuildConfig
}

func NewGitHubSourceWorker(
	db *pgxpool.Pool,
	queries genDb.Querier,
	app *githubapp.App,
	bucket SourceBucket,
	config BuildConfig,
) *GitHubSourceWorker {
	return &GitHubSourceWorker{db: db, queries: queries, app: app, bucket: bucket, config: config}
}

func (w *GitHubSourceWorker) Timeout(*river.Job[GitHubSourceArgs]) time.Duration {
	return w.config.GitHubDownloadTimeout
}

func (w *GitHubSourceWorker) Work(ctx context.Context, job *river.Job[GitHubSourceArgs]) error {
	build, err := w.queries.GetBuildByID(ctx, job.Args.BuildID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get build %s: %w", job.Args.BuildID, err)
	}
	if build.Status != genDb.BuildStatusAwaitingUpload {
		return nil
	}
	stored, err := w.store(ctx, build, job.Args.InstallationID)
	if err != nil {
		return w.fail(ctx, build, err)
	}
	if !stored {
		return nil
	}
	clusterID, err := buildCluster(ctx, w.queries, w.config)
	if err != nil {
		return w.fail(ctx, build, err)
	}
	superseded, err := queueBuild(ctx, w.db, build.ID, build.ResourceID, clusterID)
	if errors.Is(err, errBuildNotQueueable) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("queue build %s: %w", build.ID, err)
	}
	deleteBuildSources(ctx, w.queries, w.bucket, superseded...)
	return nil
}

// store downloads the commit, writes it to the bucket without GitHub's top-level folder and
// records its size and builder. It reports false when the build stopped waiting meanwhile.
func (w *GitHubSourceWorker) store(ctx context.Context, build genDb.Build, installationID int64) (bool, error) {
	if build.GitRepository == nil || build.GitCommit == nil {
		return false, fmt.Errorf("build %s names no GitHub commit", build.ID)
	}
	archive, err := w.app.Archive(ctx, installationID, *build.GitRepository, *build.GitCommit)
	if err != nil {
		return false, err
	}
	defer archive.Close()
	file, err := os.CreateTemp("", "loco-source-*.tar.gz")
	if err != nil {
		return false, fmt.Errorf("create source file: %w", err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			slog.WarnContext(ctx, "failed to close source file", "error", closeErr)
		}
		if removeErr := os.Remove(file.Name()); removeErr != nil {
			slog.WarnContext(ctx, "failed to remove source file", "error", removeErr)
		}
	}()
	limits := buildsource.Limits{
		MaxArchiveBytes: w.config.SourceMaxBytes,
		MaxContextBytes: w.config.SourceMaxContextBytes,
		MaxEntries:      w.config.SourceMaxContextFiles,
	}
	hasDockerfile, err := buildsource.Repack(
		archive,
		file,
		limits,
		path.Join(build.Context, locofile.DefaultDockerfile),
	)
	if err != nil {
		return false, err
	}
	size, err := file.Seek(0, io.SeekCurrent)
	if err != nil {
		return false, fmt.Errorf("measure source file: %w", err)
	}
	if size > w.config.SourceMaxBytes {
		return false, fmt.Errorf("%w: the source is %d bytes compressed, over %d",
			buildsource.ErrLimitExceeded, size, w.config.SourceMaxBytes)
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return false, fmt.Errorf("rewind source file: %w", err)
	}
	if err = w.bucket.Put(ctx, build.SourceKey, file, size); err != nil {
		return false, err
	}
	dockerfile := build.DockerfilePath
	if dockerfile == nil && hasDockerfile {
		dockerfile = new(locofile.DefaultDockerfile)
	}
	rows, err := w.queries.SetDownloadedBuildSource(ctx, genDb.SetDownloadedBuildSourceParams{
		ID: build.ID, SourceSize: size, DockerfilePath: dockerfile,
	})
	if err != nil {
		return false, fmt.Errorf("record downloaded source: %w", err)
	}
	return rows == 1, nil
}

// fail fails the build with a message its requester can act on and settles the deployments waiting for it.
func (w *GitHubSourceWorker) fail(ctx context.Context, build genDb.Build, cause error) error {
	// The job's timeout may have canceled ctx; the failure is still recorded.
	ctx = context.WithoutCancel(ctx)
	message := downloadFailure(cause)
	if message == gitHubSourceUnstored {
		slog.WarnContext(ctx, "failed to store a GitHub build's source", "buildId", build.ID, "error", cause)
	}
	err := withTx(ctx, w.db, func(qtx *genDb.Queries) error {
		if err := lockResource(ctx, qtx, build.ResourceID); err != nil {
			return err
		}
		if _, err := qtx.FailAwaitingBuild(
			ctx,
			genDb.FailAwaitingBuildParams{ID: build.ID, Message: message},
		); err != nil {
			return err
		}
		if err := FinishBuildDeployments(ctx, qtx, build.ID); err != nil {
			return err
		}
		return events.ObserveBuild(ctx, qtx, build.ID, build.ResourceID, events.Observation{
			Type: events.BuildFailed, Reason: events.BuildFailureSourceDownload, Message: message,
		})
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("fail build %s: %w", build.ID, err)
	}
	return nil
}

func downloadFailure(err error) string {
	if gitHubErr, ok := errors.AsType[*githubapp.Error](err); ok {
		return "download the source from GitHub: " + gitHubErr.Message
	}
	if connectErr, ok := errors.AsType[*connect.Error](err); ok {
		return connectErr.Message()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return sourceDownloadTimedOut
	}
	if errors.Is(err, buildsource.ErrInvalidArchive) || errors.Is(err, buildsource.ErrLimitExceeded) {
		return err.Error()
	}
	return gitHubSourceUnstored
}

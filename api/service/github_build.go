package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/team-loco/loco/api/audit"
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
	// GitHubSourceQueue is the River queue that downloads GitHub sources, and GitHubSourceWorkers
	// how many one API replica downloads at once, each into a temporary file.
	GitHubSourceQueue    = "github_sources"
	GitHubSourceWorkers  = 2
	gitHubSourceAttempts = 3

	// The messages a failed build shows in place of errors that can name internal hosts.
	sourceUndownloaded     = "could not download the source from GitHub; build again"
	sourceUnprepared       = "could not prepare the downloaded source; build again"
	sourceUnstored         = "could not store the downloaded source; build again"
	sourceDownloadTimedOut = "downloading the source from GitHub took too long; build again"
)

var errNoGitHubSource = rpcerr.NewCoded(
	connect.CodeFailedPrecondition, "the service has no saved GitHub source in this environment",
)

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
		opts := &river.InsertOpts{Queue: GitHubSourceQueue, MaxAttempts: gitHubSourceAttempts}
		if _, insertErr := s.jobs.InsertTx(ctx, tx, args, opts); insertErr != nil {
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

// GitHubSourceWorker downloads a GitHub build's commit into the source bucket and queues the build
// as StartBuild queues an uploaded one. GitHub and archive errors fail the build at once; other
// errors retry, and fail it on the last attempt.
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
	err = w.download(ctx, build, job.Args.InstallationID)
	switch {
	case err == nil, errors.Is(err, errBuildNotQueueable):
		return nil
	case errors.Is(err, context.Canceled):
		// The API is stopping; River runs the job again.
		return err
	case permanentSourceError(err) || job.Attempt >= job.MaxAttempts:
		return w.fail(ctx, build, err)
	default:
		return err
	}
}

// download stores the commit and queues the build, unless the build stopped waiting meanwhile or
// a newer build of the resource in the environment replaced it.
func (w *GitHubSourceWorker) download(ctx context.Context, build genDb.Build, installationID int64) error {
	stored, err := w.store(ctx, build, installationID)
	if err != nil || !stored {
		return err
	}
	superseded, err := w.supersedeByNewer(ctx, build)
	if err != nil || superseded {
		return err
	}
	return queueUploadedBuild(ctx, w.db, w.queries, w.bucket, w.config, build)
}

// store writes the commit to the bucket without GitHub's top-level folder and records its size and
// builder. It reports false, and deletes what it wrote, when the build stopped waiting meanwhile.
func (w *GitHubSourceWorker) store(ctx context.Context, build genDb.Build, installationID int64) (bool, error) {
	if build.GitRepository == nil || build.GitCommit == nil {
		return false, fmt.Errorf("build %s names no GitHub commit", build.ID)
	}
	archive, err := w.app.Archive(ctx, installationID, *build.GitRepository, *build.GitCommit)
	if err != nil {
		return false, stepFailed(sourceUndownloaded, err)
	}
	defer archive.Close()
	file, err := os.CreateTemp("", "loco-source-*.tar.gz")
	if err != nil {
		return false, stepFailed(sourceUnprepared, err)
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
	if errors.Is(err, buildsource.ErrInvalidArchive) || errors.Is(err, buildsource.ErrLimitExceeded) {
		return false, err
	}
	if err != nil {
		return false, stepFailed(sourceUndownloaded, err)
	}
	size, err := file.Seek(0, io.SeekCurrent)
	if err != nil {
		return false, stepFailed(sourceUnprepared, err)
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return false, stepFailed(sourceUnprepared, err)
	}
	if err = w.bucket.Put(ctx, build.SourceKey, file, size); err != nil {
		return false, stepFailed(sourceUnstored, err)
	}
	dockerfile := build.DockerfilePath
	if dockerfile == nil && hasDockerfile {
		dockerfile = new(locofile.DefaultDockerfile)
	}
	rows, err := w.queries.SetDownloadedBuildSource(ctx, genDb.SetDownloadedBuildSourceParams{
		ID: build.ID, SourceSize: size, DockerfilePath: dockerfile,
	})
	if err != nil {
		return false, stepFailed(sourceUnstored, err)
	}
	if rows == 0 {
		// Canceling the build deleted its source before this write; delete it again.
		if deleteErr := w.bucket.Delete(ctx, build.SourceKey); deleteErr != nil {
			slog.WarnContext(ctx, "failed to delete a canceled build's source", "buildId", build.ID, "error", deleteErr)
		}
		return false, nil
	}
	return true, nil
}

// supersedeByNewer cancels the build when a newer one of the resource in the environment exists,
// so a slow download never queues over it.
func (w *GitHubSourceWorker) supersedeByNewer(ctx context.Context, build genDb.Build) (bool, error) {
	newer, err := w.queries.GetNewerBuild(ctx, genDb.GetNewerBuildParams{
		ResourceID: build.ResourceID, OriginEnvironmentID: build.OriginEnvironmentID,
		CreatedAt: build.CreatedAt, ID: build.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look for a newer build: %w", err)
	}
	var source buildSource
	err = withTx(ctx, w.db, func(qtx *genDb.Queries) error {
		if lockErr := lockResource(ctx, qtx, build.ResourceID); lockErr != nil {
			return lockErr
		}
		canceledBy := uuid.Must(uuid.NewV7())
		var cancelErr error
		source, cancelErr = cancelBuildTx(ctx, qtx, build.ID, build.ResourceID, canceledBy,
			"superseded by build "+newer.String())
		if cancelErr != nil {
			return cancelErr
		}
		return audit.RecordSystem(ctx, qtx, audit.Action{
			ID:            canceledBy,
			Name:          audit.BuildCancelRequested,
			ResourceID:    new(build.ResourceID),
			EnvironmentID: build.OriginEnvironmentID,
			Target:        audit.Target{Type: events.SubjectBuild, ID: new(build.ID)},
			Data:          map[string]any{events.FieldSupersededBy: newer.String()},
		})
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("cancel superseded build %s: %w", build.ID, err)
	}
	deleteBuildSources(ctx, w.queries, w.bucket, source)
	return true, nil
}

// fail fails the build with a message its requester can act on and settles the deployments waiting for it.
func (w *GitHubSourceWorker) fail(ctx context.Context, build genDb.Build, cause error) error {
	// The job's timeout may have canceled ctx; the failure is still recorded.
	ctx = context.WithoutCancel(ctx)
	message := sourceFailureMessage(cause)
	slog.WarnContext(ctx, "GitHub build source failed", "buildId", build.ID, "error", cause)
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

// sourceStepError is a failure of one step of preparing the source, with the message the build shows for it.
type sourceStepError struct {
	public string
	err    error
}

func (e *sourceStepError) Error() string { return e.public + ": " + e.err.Error() }

func (e *sourceStepError) Unwrap() error { return e.err }

func stepFailed(public string, err error) error {
	return &sourceStepError{public: public, err: err}
}

// permanentSourceError reports a failure a retry cannot fix: GitHub refusing the request, a bad or
// oversized archive, or no cluster that builds.
func permanentSourceError(err error) bool {
	if gitHubErr, ok := errors.AsType[*githubapp.Error](err); ok {
		return gitHubErr.Status < http.StatusInternalServerError
	}
	_, refused := errors.AsType[*connect.Error](err)
	return refused || errors.Is(err, buildsource.ErrInvalidArchive) || errors.Is(err, buildsource.ErrLimitExceeded)
}

func sourceFailureMessage(err error) string {
	if gitHubErr, ok := errors.AsType[*githubapp.Error](err); ok {
		return "download the source from GitHub: " + gitHubErr.Message
	}
	if connectErr, ok := errors.AsType[*connect.Error](err); ok {
		return connectErr.Message()
	}
	if errors.Is(err, buildsource.ErrInvalidArchive) || errors.Is(err, buildsource.ErrLimitExceeded) {
		return err.Error()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return sourceDownloadTimedOut
	}
	if step, ok := errors.AsType[*sourceStepError](err); ok {
		return step.public
	}
	return sourceUnprepared
}

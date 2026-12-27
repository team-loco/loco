package service

import (
	"cmp"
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

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/buildsource"
	"github.com/team-loco/loco/api/pkg/githubapp"
	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	"github.com/team-loco/loco/internal/clip"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/rpcerr"
)

const (
	buildSourceTypeGitHub = buildsource.TypeGitHub
	shortCommit           = 7
	// GitHubSourceQueue downloads GitHub sources, GitHubSourceWorkers at once per replica.
	GitHubSourceQueue   = "github_sources"
	GitHubSourceWorkers = 2
	// GitHubSourceAttempts is how often a download runs before its build fails.
	GitHubSourceAttempts = 3
	// gitHubDownloadTimeout bounds one attempt; three with River's backoff end well inside the sweeper's expiry.
	gitHubDownloadTimeout = 10 * time.Minute

	// Failed builds show these messages, since the underlying errors can name internal hosts.
	sourceUndownloaded     = "could not download the source from GitHub; build again"
	sourceUnprepared       = "could not prepare the downloaded source; build again"
	sourceUnstored         = "could not store the downloaded source; build again"
	sourceDownloadTimedOut = "downloading the source from GitHub took too long; build again"
)

// errSourceDisconnected fails a build whose organization removed or replaced the connection it reads through.
var errSourceDisconnected = errors.New(
	"the organization disconnected the GitHub account this build reads from; connect it again and build again",
)

var errNoGitHubSource = rpcerr.NewCoded(
	connect.CodeFailedPrecondition, "the service has no saved GitHub source in this environment",
)

var errAlreadyOnLatestCommit = rpcerr.NewCoded(
	connect.CodeAlreadyExists, "the service already runs the latest commit of the branch",
)

// runsLatest reports whether the environment runs, in every deployed region, a build of the commit
// from the saved source as it is now.
func (s *BuildServer) runsLatest(
	ctx context.Context,
	source genDb.GithubSource,
	commit githubapp.Commit,
) (bool, error) {
	live, err := listLiveDeploymentsForEnvironment(ctx, s.queries, source.ResourceID, source.EnvironmentID)
	if err != nil || len(live) == 0 {
		return false, err
	}
	want := sourceOfSaved(source, commit.SHA)
	for _, deployment := range live {
		if deployment.BuildID == nil {
			return false, nil
		}
		build, buildErr := s.queries.GetBuildByID(ctx, *deployment.BuildID)
		if buildErr != nil {
			return false, fmt.Errorf("get build %s: %w", deployment.BuildID, buildErr)
		}
		if sourceOfBuild(build) != want {
			return false, nil
		}
	}
	return true, nil
}

// buildSourceKey is what a GitHub build is made from; builds of equal values build the same source.
type buildSourceKey struct {
	commit, repository, branch, folder, dockerfile string
}

// sourceOfBuild reads a build's source. A build without a Dockerfile uses the default one.
func sourceOfBuild(build genDb.Build) buildSourceKey {
	return buildSourceKey{
		commit:     derefString(build.GitCommit),
		repository: derefString(build.GitRepository),
		branch:     derefString(build.GitBranch),
		folder:     build.Context,
		dockerfile: dockerfileOrDefault(derefString(build.DockerfilePath)),
	}
}

// sourceOfSaved reads the source a build of commit would be made from.
func sourceOfSaved(source genDb.GithubSource, commit string) buildSourceKey {
	return buildSourceKey{
		commit:     commit,
		repository: source.Repository,
		branch:     source.Branch,
		folder:     source.Folder,
		dockerfile: dockerfileOrDefault(derefString(source.DockerfilePath)),
	}
}

func dockerfileOrDefault(dockerfile string) string {
	return cmp.Or(dockerfile, locofile.DefaultDockerfile)
}

func (s *BuildServer) CreateGitHubBuild(
	ctx context.Context,
	req *buildv1.CreateGitHubBuildRequest,
) (*buildv1.CreateGitHubBuildResponse, error) {
	environmentID, err := parseID("environment_id", req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	resource, err := s.buildableResource(ctx, req.GetResourceId())
	if err != nil {
		return nil, err
	}
	if s.github == nil {
		return nil, gitHubUnavailable()
	}
	source, err := s.queries.GetGitHubSource(ctx, genDb.GetGitHubSourceParams{
		ResourceID: resource.ID, EnvironmentID: environmentID,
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
	current, err := s.runsLatest(ctx, source, commit)
	if err != nil {
		return nil, err
	}
	if current {
		return nil, errAlreadyOnLatestCommit.Detail("%s", commit.SHA[:min(shortCommit, len(commit.SHA))])
	}

	var buildID uuid.UUID
	err = inTx(ctx, s.db, func(tx pgx.Tx) error {
		var insertErr error
		buildID, insertErr = s.queueGitHubBuild(ctx, tx, s.jobs, resource, source, commit)
		return insertErr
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

// queueGitHubBuild records a build of the commit from the saved source and queues its download in tx.
func (s buildRecorder) queueGitHubBuild(
	ctx context.Context,
	tx pgx.Tx,
	jobs *river.Client[pgx.Tx],
	resource genDb.Resource,
	source genDb.GithubSource,
	commit githubapp.Commit,
) (uuid.UUID, error) {
	buildID, err := s.insertGitHubBuild(ctx, genDb.New(tx), resource, source, commit)
	if err != nil {
		return uuid.Nil, err
	}
	args := GitHubSourceArgs{BuildID: buildID, InstallationID: source.InstallationID}
	opts := &river.InsertOpts{Queue: GitHubSourceQueue, MaxAttempts: GitHubSourceAttempts}
	if _, err = jobs.InsertTx(ctx, tx, args, opts); err != nil {
		return uuid.Nil, fmt.Errorf("queue the GitHub source download: %w", err)
	}
	return buildID, nil
}

// insertGitHubBuild records a build of the commit from the saved source, awaiting its download.
func (s buildRecorder) insertGitHubBuild(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	source genDb.GithubSource,
	commit githubapp.Commit,
) (uuid.UUID, error) {
	buildID := uuid.Must(uuid.NewV7())
	subject, _, _ := strings.Cut(commit.Message, "\n")
	err := s.insertBuild(ctx, qtx, resource, genDb.CreateBuildParams{
		ID:                  buildID,
		OriginEnvironmentID: &source.EnvironmentID,
		SourceType:          buildSourceTypeGitHub,
		SourceKey:           buildsource.Key(buildID),
		DockerfilePath:      source.DockerfilePath,
		Context:             source.Folder,
		GitCommit:           &commit.SHA,
		GitBranch:           &source.Branch,
		GitCommitMessage:    new(clip.Runes(subject, maxGitCommitMessageRunes)),
		GitRepository:       &source.Repository,
	})
	if err != nil {
		return uuid.Nil, err
	}
	return buildID, nil
}

// GitHubSourceArgs names the build whose commit a job downloads, and the installation it reads through.
type GitHubSourceArgs struct {
	BuildID        uuid.UUID `json:"build_id"`
	InstallationID int64     `json:"installation_id"`
}

func (GitHubSourceArgs) Kind() string { return "github_build_source" }

// GitHubSourceWorker stores a GitHub build's commit as its source and queues it, retrying what a retry can fix.
type GitHubSourceWorker struct {
	river.WorkerDefaults[GitHubSourceArgs]

	db      *pgxpool.Pool
	queries genDb.Querier
	app     *githubapp.App
	bucket  SourceBucket
	builds  buildRecorder
}

func NewGitHubSourceWorker(
	db *pgxpool.Pool,
	queries genDb.Querier,
	app *githubapp.App,
	bucket SourceBucket,
	config BuildConfig,
	counts *configv1.CountLimits,
) *GitHubSourceWorker {
	return &GitHubSourceWorker{
		db: db, queries: queries, app: app, bucket: bucket,
		builds: buildRecorder{config: config, counts: counts},
	}
}

func (*GitHubSourceWorker) Timeout(*river.Job[GitHubSourceArgs]) time.Duration {
	return gitHubDownloadTimeout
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
	case permanentSourceError(err), job.Attempt >= job.MaxAttempts:
		return w.fail(ctx, build, err)
	default:
		return err
	}
}

// download stores the commit and queues the build, unless the build stopped waiting or a newer one replaced it.
func (w *GitHubSourceWorker) download(ctx context.Context, build genDb.Build, installationID int64) error {
	superseded, err := w.supersedeByNewer(ctx, build)
	if err != nil || superseded {
		return err
	}
	stored, err := w.store(ctx, build, installationID)
	if err != nil || !stored {
		return err
	}
	// A newer build requested during the download replaces this one too.
	superseded, err = w.supersedeByNewer(ctx, build)
	if err != nil || superseded {
		return err
	}
	return w.builds.queueUploadedBuild(ctx, w.db, w.queries, w.bucket, build)
}

// store writes the stripped commit to the bucket and records it, or deletes it and reports false for a stopped build.
func (w *GitHubSourceWorker) store(ctx context.Context, build genDb.Build, installationID int64) (bool, error) {
	if build.GitRepository == nil || build.GitCommit == nil {
		return false, fmt.Errorf("build %s names no GitHub commit", build.ID)
	}
	connected, err := w.queries.BuildReadsThroughInstallation(ctx, genDb.BuildReadsThroughInstallationParams{
		BuildID: build.ID, InstallationID: installationID,
	})
	if err != nil {
		return false, stepFailed(sourceUndownloaded, err)
	}
	if !connected {
		return false, errSourceDisconnected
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
		MaxArchiveBytes: w.builds.config.SourceMaxBytes,
		MaxContextBytes: w.builds.config.SourceMaxContextBytes,
		MaxEntries:      w.builds.config.SourceMaxContextFiles,
	}
	hasDockerfile, err := buildsource.Repack(
		archive,
		file,
		limits,
		path.Join(build.Context, locofile.DefaultDockerfile),
	)
	if errors.Is(err, buildsource.ErrInvalidArchive) {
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

// supersedeByNewer cancels the build when the resource has a newer one in the environment.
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
	deleteBuildSources(ctx, w.queries, w.bucket, buildSource{id: build.ID, key: build.SourceKey})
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

// permanentSourceError reports a failure a retry cannot fix: GitHub refusing for good, an unusable
// archive, or a connection the organization no longer has.
func permanentSourceError(err error) bool {
	if gitHubErr, ok := errors.AsType[*githubapp.Error](err); ok {
		return !gitHubErr.Retryable()
	}
	return errors.Is(err, buildsource.ErrInvalidArchive) || errors.Is(err, errSourceDisconnected)
}

func sourceFailureMessage(err error) string {
	if gitHubErr, ok := errors.AsType[*githubapp.Error](err); ok {
		return "download the source from GitHub: " + gitHubErr.Message
	}
	if connectErr, ok := errors.AsType[*connect.Error](err); ok {
		return connectErr.Message()
	}
	if errors.Is(err, buildsource.ErrInvalidArchive) || errors.Is(err, errSourceDisconnected) {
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

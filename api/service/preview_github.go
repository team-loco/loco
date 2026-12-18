package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/team-loco/loco/api/audit"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/advisorylock"
	"github.com/team-loco/loco/api/pkg/githubapp"
	"github.com/team-loco/loco/api/purge"
	"github.com/team-loco/loco/api/reqctx"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	"github.com/team-loco/loco/internal/locofile"
)

const (
	// previewFilePath is where a repository keeps the loco.yaml its pull requests preview.
	previewFilePath = "loco.yaml"
	// pullRequestPreviewAttempts is how often a pull request's preview update runs before it is dropped.
	pullRequestPreviewAttempts = 5
	// PullRequestPreviewQueue updates pull requests' previews, PullRequestPreviewWorkers at once per
	// replica. Each update holds a session pool connection while it runs.
	PullRequestPreviewQueue   = "pull_request_previews"
	PullRequestPreviewWorkers = 2
)

// pullRequestJobs is the update of the pull request's previews, for an action that can change
// them in a repository a workspace previews or where the pull request has previews.
func (h *GitHubWebhook) pullRequestJobs(ctx context.Context, body []byte) ([]river.InsertManyParams, error) {
	var event githubapp.PullRequestEvent
	if err := json.Unmarshal(body, &event); err != nil || event.Number <= 0 {
		return nil, errInvalidPayload
	}
	if !event.ChangesPreview() {
		return nil, nil
	}
	args := PullRequestPreviewArgs{
		InstallationID: event.Installation.ID,
		Repository:     event.Repository.FullName,
		PullRequest:    event.Number,
		Sender:         event.Sender.Login,
	}
	candidates, previews, err := previewState(ctx, h.queries, args)
	if err != nil {
		return nil, err
	}
	if nothingPreviewed := len(candidates) == 0 && len(previews) == 0; nothingPreviewed {
		return nil, nil
	}
	return []river.InsertManyParams{{
		Args:       args,
		InsertOpts: &river.InsertOpts{Queue: PullRequestPreviewQueue, MaxAttempts: pullRequestPreviewAttempts},
	}}, nil
}

// previewState is the workspaces previewing the repository and the pull request's previews.
func previewState(
	ctx context.Context, queries genDb.Querier, args PullRequestPreviewArgs,
) ([]genDb.ListPreviewWorkspacesRow, []genDb.ListPullRequestPreviewsRow, error) {
	candidates, err := queries.ListPreviewWorkspaces(ctx, genDb.ListPreviewWorkspacesParams{
		InstallationID: args.InstallationID, Repository: args.Repository,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("list the workspaces building from %s: %w", args.Repository, err)
	}
	previews, err := queries.ListPullRequestPreviews(ctx, genDb.ListPullRequestPreviewsParams{
		Repository: args.Repository, PullRequest: args.PullRequest,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("list the previews of %s#%d: %w", args.Repository, args.PullRequest, err)
	}
	return candidates, previews, nil
}

// PullRequestPreviewArgs names a pull request whose previews follow it. The job reads the pull
// request from GitHub, so a delivery that arrives late cannot undo a newer one.
type PullRequestPreviewArgs struct {
	InstallationID int64  `json:"installation_id"`
	Repository     string `json:"repository"`
	PullRequest    int32  `json:"pull_request"`
	// Sender is the GitHub login whose action queued the update.
	Sender string `json:"sender"`
}

func (PullRequestPreviewArgs) Kind() string { return "preview_pull_request" }

// PullRequestPreviewWorker keeps the previews of a pull request in step with it. An open pull
// request, not a draft and not from a fork, gets a preview pr-<number> in each workspace whose
// base environment builds from the repository, deploying the loco.yaml at its head; any other
// pull request has none.
//
// The previews block is read from the pull request's base branch, which the pull request cannot
// change: its head chooses what the preview runs, but not which secrets it copies.
type PullRequestPreviewWorker struct {
	river.WorkerDefaults[PullRequestPreviewArgs]

	db *pgxpool.Pool
	// sessions holds each update's advisory lock on a connection of its own, outside any
	// transaction pooler.
	sessions *pgxpool.Pool
	queries  genDb.Querier
	github   *githubapp.App
	// Previews, Plans and Purges come from the job queue the worker runs on, so main sets them
	// before the queue starts.
	Previews *PreviewServer
	Plans    *PlanServer
	Purges   *purge.Queue
}

func NewPullRequestPreviewWorker(
	db, sessions *pgxpool.Pool, queries genDb.Querier, github *githubapp.App,
) *PullRequestPreviewWorker {
	return &PullRequestPreviewWorker{db: db, sessions: sessions, queries: queries, github: github}
}

func (w *PullRequestPreviewWorker) Work(ctx context.Context, job *river.Job[PullRequestPreviewArgs]) error {
	// One update of a pull request's previews runs at a time on every replica, and each reads the
	// pull request only once it holds the lock, so an update that read an older state cannot
	// finish after one that read a newer state. Only the job's deadline ends the wait.
	pooled, err := w.sessions.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire a connection: %w", err)
	}
	// Ending the session releases the lock however the update ends.
	conn := pooled.Hijack()
	defer func() {
		if closeErr := conn.Close(context.WithoutCancel(ctx)); closeErr != nil {
			slog.WarnContext(ctx, "close the pull request preview lock's connection", "error", closeErr)
		}
	}()
	if err = genDb.New(conn).LockPullRequestPreviews(ctx, genDb.LockPullRequestPreviewsParams{
		Class: advisorylock.PullRequestPreview,
		Key:   pullRequestKey(job.Args.Repository, job.Args.PullRequest),
	}); err != nil {
		return fmt.Errorf("lock the pull request's previews: %w", err)
	}
	return w.reconcile(ctx, job.Args)
}

// reconcile brings the pull request's previews in step with the pull request as GitHub has it now.
// A repository no workspace previews costs no GitHub calls.
func (w *PullRequestPreviewWorker) reconcile(ctx context.Context, args PullRequestPreviewArgs) error {
	candidates, previews, err := previewState(ctx, w.queries, args)
	if err != nil {
		return err
	}
	if nothingPreviewed := len(candidates) == 0 && len(previews) == 0; nothingPreviewed {
		return nil
	}
	pr, err := w.github.PullRequest(ctx, args.InstallationID, args.Repository, args.PullRequest)
	if err != nil {
		return gitHubJobError(err)
	}
	ctx = audit.WithPush(ctx, audit.Push{Login: args.Sender, Commit: pr.Head.SHA})
	if unpreviewable(pr) != "" {
		return w.tearDown(ctx, previews)
	}
	settings, err := w.previewSettings(ctx, args, pr.Base.Ref)
	if err != nil {
		return err
	}
	if settings == nil {
		return w.tearDown(ctx, previews)
	}
	bases := make(map[uuid.UUID]bool, len(candidates))
	for _, candidate := range candidates {
		if candidate.Slug == settings.Base {
			bases[candidate.WorkspaceID] = true
		}
	}
	// A workspace whose environment the base no longer names keeps no preview of the pull request.
	stale := slices.DeleteFunc(slices.Clone(previews), func(preview genDb.ListPullRequestPreviewsRow) bool {
		return bases[preview.WorkspaceID]
	})
	if err = w.tearDown(ctx, stale); err != nil {
		return err
	}
	file, refusal, err := w.headFile(ctx, args, pr)
	if err != nil {
		return err
	}
	if refusal != "" {
		// The pull request's next push tries again.
		slog.InfoContext(ctx, "pull request preview refused", "repository", args.Repository,
			"pullRequest", args.PullRequest, "error", refusal)
		return nil
	}
	for _, candidate := range candidates {
		if candidate.Slug != settings.Base {
			continue
		}
		err = w.deploy(ctx, candidate.WorkspaceID, settings, file, args, pr)
		if errors.Is(err, errRevisionMoved) || errors.Is(err, errImagesMoved) {
			// Something else changed the preview between the plan and the apply: River retries.
			return err
		}
		if refusal, refused := pushRefusal(err); refused {
			// The pull request's next event tries again; the other workspaces go on.
			slog.InfoContext(ctx, "pull request preview refused", "workspaceId", candidate.WorkspaceID,
				"repository", args.Repository, "pullRequest", args.PullRequest, "error", refusal)
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// unpreviewable is why the pull request gets no preview, or empty when it gets one.
func unpreviewable(pr githubapp.PullRequest) string {
	switch {
	case !pr.Open():
		return "the pull request is closed"
	case pr.Draft:
		return "the pull request is a draft"
	case pr.Fork():
		return "the pull request is from a fork"
	}
	return ""
}

// headFile is the loco.yaml at the pull request's head, or why the pull request gets no preview:
// its head has none, or one GitHub cannot serve as a single file.
func (w *PullRequestPreviewWorker) headFile(
	ctx context.Context, args PullRequestPreviewArgs, pr githubapp.PullRequest,
) (file []byte, refusal string, err error) {
	file, err = w.github.File(ctx, args.InstallationID, args.Repository, previewFilePath, pr.Head.SHA)
	switch {
	case githubapp.NotFound(err):
		return nil, "the pull request's head has no " + previewFilePath, nil
	case githubapp.Permanent(err):
		return nil, "the " + previewFilePath + " at the pull request's head cannot be read as one file of at most 1 MB", nil
	}
	return file, "", err
}

// previewSettings is the previews block of the loco.yaml at ref, the pull request's base branch;
// nil when the branch has no loco.yaml or no previews block. An invalid loco.yaml cancels the job
// and leaves the previews as they are: the branch's next valid file decides them.
func (w *PullRequestPreviewWorker) previewSettings(
	ctx context.Context, args PullRequestPreviewArgs, ref string,
) (*locofile.Previews, error) {
	data, err := w.github.File(ctx, args.InstallationID, args.Repository, previewFilePath, ref)
	if githubapp.NotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, gitHubJobError(err)
	}
	file, err := locofile.Parse(data)
	if err != nil {
		return nil, river.JobCancel(fmt.Errorf("the loco.yaml of %s is invalid: %w", ref, err))
	}
	return file.Previews, nil
}

// deploy makes or refreshes the pull request's preview in the workspace and applies file to it,
// building each service and job that builds from a repository.
func (w *PullRequestPreviewWorker) deploy(
	ctx context.Context,
	workspaceID uuid.UUID,
	settings *locofile.Previews,
	file []byte,
	args PullRequestPreviewArgs,
	pr githubapp.PullRequest,
) error {
	ctx = reqctx.WithPrincipal(ctx, pullRequestPrincipal(workspaceID))
	env, _, _, err := w.Previews.ensurePreview(ctx, previewTarget{
		workspaceID: workspaceID,
		settings:    settings,
		slug:        "pr-" + strconv.Itoa(int(pr.Number)),
		ref:         pr.Head.Ref,
		repository:  args.Repository,
		pullRequest: new(pr.Number),
	})
	if err != nil {
		return err
	}
	builds, err := repositoryBuildNames(file)
	if err != nil {
		return err
	}
	// The apply refuses a plan with errors.
	plan, err := w.Plans.Plan(ctx, &planv1.PlanRequest{File: file, EnvironmentId: env.ID.String()})
	if err != nil {
		return err
	}
	_, err = w.Plans.Apply(ctx, &planv1.ApplyRequest{
		File:               file,
		EnvironmentId:      env.ID.String(),
		Revision:           plan.GetRevision(),
		Images:             plan.GetImages(),
		ConfirmDestructive: true,
		ConfirmImport:      true,
		RepositoryBuilds:   builds,
		Commit:             &deploymentv1.SourceCommit{Sha: pr.Head.SHA},
	})
	return err
}

// repositoryBuildNames names the services and jobs a preview of file builds from a repository.
func repositoryBuildNames(file []byte) ([]string, error) {
	parsed, err := locofile.Parse(file)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidLocofile).WithCause(err)
	}
	services, err := locofile.Resolve(parsed, locofile.PreviewEnvironment)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidLocofile).WithCause(err)
	}
	jobs, err := locofile.ResolveJobs(parsed, locofile.PreviewEnvironment)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidLocofile).WithCause(err)
	}
	var names []string
	for name, service := range services {
		if service.Repo != "" {
			names = append(names, name)
		}
	}
	for name, job := range jobs {
		if job.Repo != "" {
			names = append(names, name)
		}
	}
	return names, nil
}

// tearDown deletes the pull request's previews.
func (w *PullRequestPreviewWorker) tearDown(ctx context.Context, previews []genDb.ListPullRequestPreviewsRow) error {
	for _, preview := range previews {
		envID := preview.EnvironmentID
		err := inTx(ctx, w.db, func(tx pgx.Tx) error {
			qtx := genDb.New(tx)
			if _, lockErr := lockEnvironment(ctx, qtx, envID); errors.Is(lockErr, ErrEnvironmentNotFound) {
				return nil
			} else if lockErr != nil {
				return lockErr
			}
			env, getErr := qtx.GetEnvironmentByID(ctx, envID)
			if getErr != nil {
				return fmt.Errorf("get preview environment %s: %w", envID, getErr)
			}
			return tearDownPreview(ctx, tx, w.Purges, env, audit.Record)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// pullRequestPrincipal is who a pull request's preview deploys as: the system, with every scope
// of the workspace, which covers making the preview and planning and applying its file. Admin
// covers the deletes of a commit that drops a service; in a preview a delete only removes the
// service from the preview, or deletes a resource only the preview runs.
func pullRequestPrincipal(workspaceID uuid.UUID) reqctx.Principal {
	return reqctx.Principal{Scopes: []genDb.EntityScope{
		{EntityType: genDb.EntityTypeWorkspace, EntityID: workspaceID, Scope: genDb.ScopeRead},
		{EntityType: genDb.EntityTypeWorkspace, EntityID: workspaceID, Scope: genDb.ScopeWrite},
		{EntityType: genDb.EntityTypeWorkspace, EntityID: workspaceID, Scope: genDb.ScopeAdmin},
	}}
}

// gitHubJobError cancels the job for an answer GitHub would give again, such as a pull request or
// file it does not have, and retries it for any other.
func gitHubJobError(err error) error {
	if githubapp.Permanent(err) {
		return river.JobCancel(err)
	}
	return err
}

// pullRequestKey names the pull request NUMBER of the repository OWNER/REPO, ignoring case.
func pullRequestKey(repository string, number int32) string {
	return strings.ToLower(repository) + "#" + strconv.Itoa(int(number))
}

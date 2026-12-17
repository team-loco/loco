package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
	// previewCommentMarker starts the app's comment on a pull request, which says where its
	// previews run or why they do not.
	previewCommentMarker = "<!-- loco:preview -->"
	shortSHALength       = 7
)

// pullRequestJobs is the update of the pull request's previews, for an action that can change
// them.
func pullRequestJobs(body []byte) ([]river.InsertManyParams, error) {
	var event githubapp.PullRequestEvent
	if err := json.Unmarshal(body, &event); err != nil || event.Number <= 0 {
		return nil, errInvalidPayload
	}
	if !event.ChangesPreview() {
		return nil, nil
	}
	return []river.InsertManyParams{{
		Args: PullRequestPreviewArgs{
			InstallationID: event.Installation.ID,
			Repository:     event.Repository.FullName,
			PullRequest:    event.Number,
		},
		InsertOpts: &river.InsertOpts{MaxAttempts: pullRequestPreviewAttempts},
	}}, nil
}

// PullRequestPreviewArgs names a pull request whose previews follow it. The job reads the pull
// request from GitHub, so a delivery that arrives late cannot undo a newer one.
type PullRequestPreviewArgs struct {
	InstallationID int64  `json:"installation_id"`
	Repository     string `json:"repository"`
	PullRequest    int32  `json:"pull_request"`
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

	db      *pgxpool.Pool
	queries genDb.Querier
	github  *githubapp.App
	// webURL is the dashboard the pull request's comment links to; empty leaves the links out.
	webURL string
	// Previews, Plans and Purges come from the job queue the worker runs on, so main sets them
	// before the queue starts.
	Previews *PreviewServer
	Plans    *PlanServer
	Purges   *purge.Queue
}

func NewPullRequestPreviewWorker(
	db *pgxpool.Pool, queries genDb.Querier, github *githubapp.App, webURL string,
) *PullRequestPreviewWorker {
	return &PullRequestPreviewWorker{
		db: db, queries: queries, github: github, webURL: strings.TrimSuffix(webURL, "/"),
	}
}

func (w *PullRequestPreviewWorker) Work(ctx context.Context, job *river.Job[PullRequestPreviewArgs]) error {
	// One update of a pull request's previews runs at a time on every replica, and each reads the
	// pull request only once it holds the lock, so an update that read an older state cannot
	// finish after one that read a newer state.
	pooled, err := w.db.Acquire(ctx)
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
		Key:   strings.ToLower(job.Args.Repository) + "#" + strconv.Itoa(int(job.Args.PullRequest)),
	}); err != nil {
		return fmt.Errorf("lock the pull request's previews: %w", err)
	}
	return w.reconcile(ctx, job.Args)
}

// reconcile brings the pull request's previews in step with the pull request as GitHub has it now.
func (w *PullRequestPreviewWorker) reconcile(ctx context.Context, args PullRequestPreviewArgs) error {
	pr, err := w.github.PullRequest(ctx, args.InstallationID, args.Repository, args.PullRequest)
	if err != nil {
		return gitHubJobError(err)
	}
	ctx = audit.WithPush(ctx, audit.Push{Login: pr.User.Login, Commit: pr.Head.SHA})
	switch {
	case !pr.Open():
		return w.tearDown(ctx, args, "the pull request is closed")
	case pr.Draft:
		return w.tearDown(ctx, args, "the pull request is a draft")
	case pr.Fork():
		return w.tearDown(ctx, args, "the pull request is from a fork")
	}
	settings, err := w.previewSettings(ctx, args, pr.Base.Ref)
	if err != nil || settings == nil {
		if err == nil {
			err = w.tearDown(ctx, args, "the loco.yaml of "+pr.Base.Ref+" has no previews block")
		}
		return err
	}
	file, err := w.github.File(ctx, args.InstallationID, args.Repository, previewFilePath, pr.Head.SHA)
	if err != nil {
		return gitHubJobError(err)
	}
	workspaces, err := w.queries.ListPreviewWorkspaces(ctx, genDb.ListPreviewWorkspacesParams{
		InstallationID: args.InstallationID, Repository: args.Repository, Base: settings.Base,
	})
	if err != nil {
		return fmt.Errorf("list the workspaces previewing %s: %w", args.Repository, err)
	}
	slug := "pr-" + strconv.Itoa(int(pr.Number))
	previews := make([]previewOutcome, 0, len(workspaces))
	for _, workspace := range workspaces {
		domains, deployErr := w.deploy(ctx, workspace.WorkspaceID, settings, file, args, pr, slug)
		if errors.Is(deployErr, errRevisionMoved) || errors.Is(deployErr, errImagesMoved) {
			// Something else changed the preview between the plan and the apply: River retries.
			return deployErr
		}
		outcome := previewOutcome{link: w.previewLink(workspace, slug), domains: domains}
		if refusal, refused := pushRefusal(deployErr); refused {
			// The pull request's next event tries again; the other workspaces go on.
			slog.InfoContext(ctx, "pull request preview refused", "workspaceId", workspace.WorkspaceID,
				"repository", args.Repository, "pullRequest", args.PullRequest, "error", refusal)
			outcome.refusal = refusal.Message()
		} else if deployErr != nil {
			return deployErr
		}
		previews = append(previews, outcome)
	}
	if len(previews) > 0 {
		w.comment(ctx, args, deployedComment(pr.Head.SHA, previews))
	}
	return nil
}

// previewOutcome is how a pull request's update went in one workspace: the hostnames its preview
// serves, or why it was refused.
type previewOutcome struct {
	link    string
	domains []string
	refusal string
}

// previewLink is the dashboard page of the workspace's preview, or empty without a dashboard.
func (w *PullRequestPreviewWorker) previewLink(workspace genDb.ListPreviewWorkspacesRow, slug string) string {
	if w.webURL == "" {
		return ""
	}
	return fmt.Sprintf("%s/org/%s/wks/%s/resources?env=%s", w.webURL, workspace.OrgID, workspace.WorkspaceID, slug)
}

// deployedComment says, for each workspace, where the pull request's preview of commit runs, or
// why it was refused.
func deployedComment(commit string, previews []previewOutcome) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Loco preview** of `%s`\n", commit[:min(len(commit), shortSHALength)])
	for _, preview := range previews {
		b.WriteString("\n- ")
		switch {
		case preview.refusal != "":
			b.WriteString("Not deployed: " + preview.refusal)
		case len(preview.domains) == 0:
			b.WriteString("Deploying, with no public hostname")
		default:
			urls := make([]string, 0, len(preview.domains))
			for _, domain := range preview.domains {
				urls = append(urls, "https://"+domain)
			}
			b.WriteString("Deploying to " + strings.Join(urls, ", "))
		}
		if preview.link != "" {
			b.WriteString(" · [Open in Loco](" + preview.link + ")")
		}
	}
	return b.String()
}

// comment writes body into the app's comment on the pull request. The previews are already
// updated, so a comment GitHub refuses is logged, not retried.
func (w *PullRequestPreviewWorker) comment(ctx context.Context, args PullRequestPreviewArgs, body string) {
	err := w.github.SetComment(ctx, args.InstallationID, args.Repository, args.PullRequest, previewCommentMarker, body)
	if err != nil {
		slog.WarnContext(ctx, "comment on the pull request's previews", "repository", args.Repository,
			"pullRequest", args.PullRequest, "error", err)
	}
}

// previewSettings is the previews block of the loco.yaml at ref, the pull request's base branch;
// nil when the branch has no loco.yaml or no previews block.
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
		slog.InfoContext(ctx, "pull request not previewed: the base branch's loco.yaml is invalid",
			"repository", args.Repository, "ref", ref, "error", err)
		return nil, nil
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
	slug string,
) ([]string, error) {
	ctx = reqctx.WithPrincipal(ctx, pullRequestPrincipal(workspaceID))
	env, _, _, err := w.Previews.ensurePreview(ctx, previewTarget{
		workspaceID: workspaceID,
		settings:    settings,
		slug:        slug,
		ref:         pr.Head.Ref,
		repository:  args.Repository,
		pullRequest: new(pr.Number),
	})
	if err != nil {
		return nil, err
	}
	builds, err := repositoryBuildNames(file)
	if err != nil {
		return nil, err
	}
	// The apply refuses a plan with errors.
	plan, err := w.Plans.Plan(ctx, &planv1.PlanRequest{File: file, EnvironmentId: env.ID.String()})
	if err != nil {
		return nil, err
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
	if err != nil {
		return nil, err
	}
	domains, err := w.queries.ListEnvironmentDomains(ctx, env.ID)
	if err != nil {
		return nil, fmt.Errorf("list the domains of preview %s: %w", env.ID, err)
	}
	return domains, nil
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

// tearDown deletes the pull request's previews in every workspace, and says why in the pull
// request's comment when it had any.
func (w *PullRequestPreviewWorker) tearDown(ctx context.Context, args PullRequestPreviewArgs, reason string) error {
	previews, err := w.queries.ListPullRequestPreviews(ctx, genDb.ListPullRequestPreviewsParams{
		Repository: args.Repository, PullRequest: args.PullRequest,
	})
	if err != nil {
		return fmt.Errorf("list the previews of %s#%d: %w", args.Repository, args.PullRequest, err)
	}
	for _, envID := range previews {
		err = inTx(ctx, w.db, func(tx pgx.Tx) error {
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
	if len(previews) > 0 {
		w.comment(ctx, args, "**Loco preview** deleted: "+reason+".")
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
	githubErr, ok := errors.AsType[*githubapp.Error](err)
	if ok && !githubErr.Retryable() {
		return river.JobCancel(err)
	}
	return err
}

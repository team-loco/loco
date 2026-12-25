package service

import (
	"cmp"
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
	shortSHALength             = 7
	// PullRequestPreviewQueue updates pull requests' previews, PullRequestPreviewWorkers at once per
	// replica. Each update holds a session pool connection while it runs.
	PullRequestPreviewQueue   = "pull_request_previews"
	PullRequestPreviewWorkers = 2
)

// pullRequestJobs is an update of the pull request's previews for each connected organization that
// previews the repository or has previews of the pull request, for an action that can change them.
func (h *GitHubWebhook) pullRequestJobs(ctx context.Context, body []byte) ([]river.InsertManyParams, error) {
	var event githubapp.PullRequestEvent
	if err := json.Unmarshal(body, &event); err != nil || event.Number <= 0 {
		return nil, errInvalidPayload
	}
	if !event.ChangesPreview() {
		return nil, nil
	}
	orgIDs, err := h.queries.ListPullRequestOrgs(ctx, genDb.ListPullRequestOrgsParams{
		InstallationID: event.Installation.ID, Repository: event.Repository.FullName, PullRequest: event.Number,
	})
	if err != nil {
		return nil, fmt.Errorf("list the organizations previewing %s: %w", event.Repository.FullName, err)
	}
	jobs := make([]river.InsertManyParams, 0, len(orgIDs))
	for _, orgID := range orgIDs {
		jobs = append(jobs, river.InsertManyParams{
			Args: PullRequestPreviewArgs{
				OrgID:          orgID,
				InstallationID: event.Installation.ID,
				Repository:     event.Repository.FullName,
				PullRequest:    event.Number,
				Sender:         event.Sender.Login,
			},
			InsertOpts: &river.InsertOpts{Queue: PullRequestPreviewQueue, MaxAttempts: pullRequestPreviewAttempts},
		})
	}
	return jobs, nil
}

// previewState is the organization's workspaces previewing the repository and its previews of the
// pull request: neither once it disconnected the installation.
func previewState(
	ctx context.Context, queries genDb.Querier, args PullRequestPreviewArgs,
) ([]genDb.ListPreviewWorkspacesRow, []genDb.ListPullRequestPreviewsRow, error) {
	candidates, err := queries.ListPreviewWorkspaces(ctx, genDb.ListPreviewWorkspacesParams{
		OrgID: args.OrgID, InstallationID: args.InstallationID, Repository: args.Repository,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("list the workspaces building from %s: %w", args.Repository, err)
	}
	previews, err := queries.ListPullRequestPreviews(ctx, genDb.ListPullRequestPreviewsParams{
		OrgID: args.OrgID, InstallationID: args.InstallationID,
		Repository: args.Repository, PullRequest: args.PullRequest,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("list the previews of %s#%d: %w", args.Repository, args.PullRequest, err)
	}
	return candidates, previews, nil
}

// PullRequestPreviewArgs names a pull request whose previews in one organization follow it. The job
// reads the pull request from GitHub, so a delivery that arrives late cannot undo a newer one.
type PullRequestPreviewArgs struct {
	OrgID          uuid.UUID `json:"org_id"`
	InstallationID int64     `json:"installation_id"`
	Repository     string    `json:"repository"`
	PullRequest    int32     `json:"pull_request"`
	// Sender is the GitHub login whose action queued the update.
	Sender string `json:"sender"`
}

func (PullRequestPreviewArgs) Kind() string { return "preview_pull_request" }

// PullRequestPreviewWorker keeps an organization's previews of a pull request in step with it. An
// open pull request, not a draft and not from a fork, gets a preview pr-<number> in each workspace
// whose base environment builds from the repository, deploying the loco.yaml at its head; any other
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
	// webURL is the dashboard the pull request's comment links to; empty leaves the links out.
	webURL string
	// Previews, Plans and Purges come from the job queue the worker runs on, so main sets them
	// before the queue starts.
	Previews *PreviewServer
	Plans    *PlanServer
	Purges   *purge.Queue
}

func NewPullRequestPreviewWorker(
	db, sessions *pgxpool.Pool, queries genDb.Querier, github *githubapp.App, webURL string,
) *PullRequestPreviewWorker {
	return &PullRequestPreviewWorker{
		db: db, sessions: sessions, queries: queries, github: github, webURL: strings.TrimSuffix(webURL, "/"),
	}
}

func (w *PullRequestPreviewWorker) Work(ctx context.Context, job *river.Job[PullRequestPreviewArgs]) error {
	// One update of an organization's previews of a pull request runs at a time on every replica, and
	// each reads the pull request only once it holds the lock, so an update that read an older state cannot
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
		Key:   previewLockKey(job.Args),
	}); err != nil {
		return fmt.Errorf("lock the pull request's previews: %w", err)
	}
	return w.reconcile(ctx, job.Args)
}

// previewLockKey names the organization's previews of the pull request.
func previewLockKey(args PullRequestPreviewArgs) string {
	return args.OrgID.String() + ":" + pullRequestKey(args.Repository, args.PullRequest)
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
	if reason := unpreviewable(pr); reason != "" {
		return w.retire(ctx, args, previews, reason)
	}
	settings, err := w.previewSettings(ctx, args, pr.Base.Ref)
	if err != nil {
		return err
	}
	if settings == nil {
		return w.retire(ctx, args, previews, "the loco.yaml of "+pr.Base.Ref+" has no previews block")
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
	if len(bases) == 0 {
		return w.retire(ctx, args, stale, "no workspace has the environment "+settings.Base+
			" the loco.yaml of "+pr.Base.Ref+" names as the base")
	}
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
	}
	var outcomes []previewOutcome
	for _, candidate := range candidates {
		if candidate.Slug != settings.Base {
			continue
		}
		outcome := previewOutcome{refusal: refusal}
		if refusal == "" {
			var deployErr error
			if outcome, deployErr = w.previewIn(ctx, candidate, settings, file, args, pr); deployErr != nil {
				// River retries the update; the comment keeps what is already done until then.
				w.commentOutcomes(ctx, args, pr, outcomes)
				return deployErr
			}
		}
		outcomes = append(outcomes, outcome)
	}
	w.commentOutcomes(ctx, args, pr, outcomes)
	return nil
}

// commentOutcomes writes the outcomes of the pull request's update into the app's comment on it.
func (w *PullRequestPreviewWorker) commentOutcomes(
	ctx context.Context, args PullRequestPreviewArgs, pr githubapp.PullRequest, outcomes []previewOutcome,
) {
	if len(outcomes) > 0 {
		comment(ctx, args, w.github.SetComment, deployedComment(pr.Head.SHA, outcomes))
	}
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

// previewIn makes or refreshes the pull request's preview in the candidate's workspace and deploys
// file to it. A refusal is the outcome's, and the pull request's next event tries again; an apply
// that raced with another change of the preview returns its error for River to retry.
func (w *PullRequestPreviewWorker) previewIn(
	ctx context.Context,
	candidate genDb.ListPreviewWorkspacesRow,
	settings *locofile.Previews,
	file []byte,
	args PullRequestPreviewArgs,
	pr githubapp.PullRequest,
) (previewOutcome, error) {
	ctx = reqctx.WithPrincipal(ctx, pullRequestPrincipal(candidate.WorkspaceID))
	slug := "pr-" + strconv.Itoa(int(pr.Number))
	var outcome previewOutcome
	env, _, _, err := w.Previews.ensurePreview(ctx, previewTarget{
		workspaceID: candidate.WorkspaceID,
		settings:    settings,
		slug:        slug,
		ref:         pr.Head.Ref,
		repository:  args.Repository,
		pullRequest: new(pr.Number),
	})
	if err == nil {
		// The preview exists from here on, so the dashboard can open it.
		outcome.link = w.previewLink(args.OrgID, candidate.WorkspaceID, slug)
		outcome.domains, err = w.deploy(ctx, env, file, pr)
	}
	if errors.Is(err, errRevisionMoved) || errors.Is(err, errImagesMoved) {
		return outcome, err
	}
	if refusal, refused := pushRefusal(err); refused {
		slog.InfoContext(ctx, "pull request preview refused", "workspaceId", candidate.WorkspaceID,
			"repository", args.Repository, "pullRequest", args.PullRequest, "error", refusal)
		outcome.refusal = cmp.Or(refusal.Message(), refusal.Code().String())
		return outcome, nil
	}
	return outcome, err
}

// previewOutcome is how a pull request's update went in one workspace: the hostnames its preview
// serves, or why it was refused.
type previewOutcome struct {
	link    string
	domains []string
	refusal string
}

// previewLink is the dashboard page of the workspace's preview, or empty without a dashboard.
func (w *PullRequestPreviewWorker) previewLink(orgID, workspaceID uuid.UUID, slug string) string {
	if w.webURL == "" {
		return ""
	}
	return fmt.Sprintf("%s/org/%s/wks/%s/resources?env=%s", w.webURL, orgID, workspaceID, slug)
}

// deployedComment says, for each workspace, where the pull request's preview of commit runs, or
// why it was refused.
func deployedComment(commit string, previews []previewOutcome) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Loco preview** of `%s`\n", commit[:min(len(commit), shortSHALength)])
	for _, preview := range previews {
		b.WriteString("\n- ")
		switch {
		case strings.TrimSpace(preview.refusal) != "":
			b.WriteString("Not deployed: " + codeSpan(preview.refusal))
		case preview.refusal != "":
			b.WriteString("Not deployed")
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

// codeSpan quotes s as inline code, so GitHub renders no markdown in it and pings nobody it names.
func codeSpan(s string) string {
	s = strings.NewReplacer("\r", " ", "\n", " ").Replace(s)
	longest, run := 0, 0
	for _, r := range s {
		if r != '`' {
			run = 0
			continue
		}
		run++
		longest = max(longest, run)
	}
	if strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") {
		s = " " + s + " "
	}
	fence := strings.Repeat("`", longest+1)
	return fence + s + fence
}

// previewCommentMarker starts the app's comment on a pull request for one organization, which says
// where its previews run or why they do not. Each organization's comment has its own marker.
func previewCommentMarker(orgID uuid.UUID) string {
	return "<!-- loco:preview " + orgID.String() + " -->"
}

// comment writes body into the organization's comment on the pull request with write, githubapp's SetComment or
// UpdateComment. The previews are already updated, so a comment GitHub refuses is logged, not
// retried.
func comment(
	ctx context.Context,
	args PullRequestPreviewArgs,
	write func(ctx context.Context, installationID int64, fullName string, number int32, marker, body string) error,
	body string,
) {
	err := write(ctx, args.InstallationID, args.Repository, args.PullRequest, previewCommentMarker(args.OrgID), body)
	if err != nil {
		slog.WarnContext(ctx, "comment on the pull request's previews", "repository", args.Repository,
			"pullRequest", args.PullRequest, "error", err)
	}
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

// deploy applies file to the pull request's preview env, building each service and job that
// builds from a repository, and returns the preview's public hostnames.
func (w *PullRequestPreviewWorker) deploy(
	ctx context.Context, env genDb.Environment, file []byte, pr githubapp.PullRequest,
) ([]string, error) {
	builds, hostnames, err := previewFileNames(file, env.Slug)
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
	if len(hostnames) == 0 {
		return nil, nil
	}
	domains, err := w.queries.ListEnvironmentDomainNames(ctx, genDb.ListEnvironmentDomainNamesParams{
		EnvironmentID: env.ID, Domains: hostnames,
	})
	if err != nil {
		return nil, fmt.Errorf("list the domains of preview %s: %w", env.ID, err)
	}
	slices.Sort(domains)
	return domains, nil
}

// previewFileNames names the services and jobs a preview of file builds from a repository, and
// the hostnames its services ask for in the preview slug.
func previewFileNames(file []byte, slug string) (builds, hostnames []string, err error) {
	parsed, err := locofile.Parse(file)
	if err != nil {
		return nil, nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidLocofile).WithCause(err)
	}
	services, err := locofile.Resolve(parsed, locofile.PreviewEnvironment)
	if err != nil {
		return nil, nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidLocofile).WithCause(err)
	}
	jobs, err := locofile.ResolveJobs(parsed, locofile.PreviewEnvironment)
	if err != nil {
		return nil, nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidLocofile).WithCause(err)
	}
	for name, service := range services {
		if service.Repo != "" {
			builds = append(builds, name)
		}
		for _, domain := range service.Domains {
			hostnames = append(hostnames, locofile.PreviewDomain(domain, slug))
		}
	}
	for name, job := range jobs {
		if job.Repo != "" {
			builds = append(builds, name)
		}
	}
	return builds, hostnames, nil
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

// retire deletes every preview of the pull request, and says why in the app's comment on the pull
// request when it has one, even when every preview was deleted or expired before.
func (w *PullRequestPreviewWorker) retire(
	ctx context.Context, args PullRequestPreviewArgs, previews []genDb.ListPullRequestPreviewsRow, reason string,
) error {
	if err := w.tearDown(ctx, previews); err != nil {
		return err
	}
	comment(ctx, args, w.github.UpdateComment, "**Loco preview** deleted: "+reason+".")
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

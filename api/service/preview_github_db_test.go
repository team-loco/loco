package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertest"
	"github.com/riverqueue/river/rivertype"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/db"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/advisorylock"
	"github.com/team-loco/loco/api/pkg/imageresolver"
	"github.com/team-loco/loco/api/reqctx"
	"github.com/team-loco/loco/internal/githubtest"
	"github.com/team-loco/loco/internal/locofile"
)

const (
	pullRequestBranch = "feature/checkout"
	pullRequestHead   = "7777777777777777777777777777777777777777"
	pullRequestNumber = 7
	acmeRepoID        = 42
	previewPR7        = "pr-7"
)

// pullRequestFixture is a workspace whose base environment runs the worker from Acme/Web, and
// whose default branch's loco.yaml turns previews on. Pull request 7 is open from a branch of
// the same repository, and its loco.yaml asks for a secret the base does not have.
type pullRequestFixture struct {
	*repoPlanFixture
	webhook *GitHubWebhook
	worker  *PullRequestPreviewWorker
}

func newPullRequestFixture(t *testing.T) *pullRequestFixture {
	t.Helper()
	f := newRepoPlanFixture(t)
	base, err := f.queries.GetEnvironmentByID(t.Context(), f.envID)
	if err != nil {
		t.Fatal(err)
	}
	file := planFileHeader + repoFileWorker
	f.apply(t, file, nil)
	if _, saved := f.source(t); !saved {
		t.Fatal("the base environment saved no source for the worker")
	}
	f.github.UpdateRepo(acmeRepo, func(repo *githubtest.Repo) {
		repo.ID = acmeRepoID
		repo.Branches[pullRequestBranch] = githubtest.Commit{SHA: pullRequestHead, Message: "Add checkout"}
		repo.Files = map[string]map[string]string{
			defaultBranch:   {previewFilePath: file + "previews:\n  base: " + base.Slug + "\n"},
			pullRequestHead: {previewFilePath: file + "previews:\n  base: " + base.Slug + "\n  secrets: [STOLEN]\n"},
		}
		repo.PullRequests = map[int32]githubtest.PullRequest{pullRequestNumber: {
			State: "open", HeadRef: pullRequestBranch, HeadSHA: pullRequestHead, HeadRepoID: acmeRepoID,
			BaseRef: defaultBranch,
		}}
	})
	worker := NewPullRequestPreviewWorker(f.pool, f.pool, f.queries, f.server.github, "")
	secrets := NewSecretServer(f.pool, f.queries, newTestKeyProvider(t, "k1"), testSecretConfig(), testSecretCounts())
	worker.Previews = NewPreviewServer(f.pool, f.queries, limits.Defaults(), secrets)
	worker.Plans, worker.Purges = f.server, mustPurgeQueue(f.pool)
	return &pullRequestFixture{
		repoPlanFixture: f,
		webhook:         NewGitHubWebhook(f.pool, f.queries, f.server.jobs, pushSecret),
		worker:          worker,
	}
}

// closePullRequest closes pull request 7.
func (f *pullRequestFixture) closePullRequest(t *testing.T) {
	t.Helper()
	f.setPullRequest(t, func(pr *githubtest.PullRequest) { pr.State = "closed" })
}

func (f *pullRequestFixture) setPullRequest(t *testing.T, update func(*githubtest.PullRequest)) {
	t.Helper()
	f.github.UpdateRepo(acmeRepo, func(repo *githubtest.Repo) {
		pr := repo.PullRequests[pullRequestNumber]
		update(&pr)
		repo.PullRequests[pullRequestNumber] = pr
	})
}

// work runs the update of pull request 7's previews.
func (f *pullRequestFixture) work(t *testing.T) {
	t.Helper()
	if err := f.tryWork(t.Context(), pushLogin); err != nil {
		t.Fatalf("work the pull request: %v", err)
	}
}

// tryWork runs the update of pull request 7's previews that sender's event queued.
func (f *pullRequestFixture) tryWork(ctx context.Context, sender string) error {
	return f.tryWorkOrg(ctx, f.tenant.orgID, sender)
}

// tryWorkOrg is tryWork for the organization's previews.
func (f *pullRequestFixture) tryWorkOrg(ctx context.Context, orgID uuid.UUID, sender string) error {
	job := &river.Job[PullRequestPreviewArgs]{Args: PullRequestPreviewArgs{
		OrgID: orgID, InstallationID: acmeInstallation, Repository: acmeRepo,
		PullRequest: pullRequestNumber, Sender: sender,
	}}
	return f.worker.Work(rivertest.WorkContext(ctx, f.server.jobs), job)
}

// preview returns the workspace's preview pr-7, or false without one.
func (f *pullRequestFixture) preview(t *testing.T) (genDb.Environment, bool) {
	t.Helper()
	env, err := f.queries.GetEnvironmentBySlug(t.Context(), genDb.GetEnvironmentBySlugParams{
		WorkspaceID: f.workspaceID(t), Slug: previewPR7,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return env, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return env, true
}

func TestPullRequestPreviewBuildsTheBranchWithTheBaseBranchsSettings(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)

	f.work(t)
	env, found := f.preview(t)
	if !found {
		t.Fatal("the open pull request has no preview")
	}
	preview, err := f.queries.GetPreview(t.Context(), env.ID)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Repository != acmeRepo || preview.GitRef != pullRequestBranch || preview.PullRequest == nil ||
		*preview.PullRequest != pullRequestNumber {
		t.Fatalf("preview = %+v, want %s#%d at %s", preview, acmeRepo, pullRequestNumber, pullRequestBranch)
	}
	var workerID uuid.UUID
	if err = f.pool.QueryRow(t.Context(), "SELECT id FROM resources WHERE workspace_id = $1 AND slug = $2",
		f.workspaceID(t), applyWorker).Scan(&workerID); err != nil {
		t.Fatalf("get the worker: %v", err)
	}
	source, err := f.queries.GetGitHubSource(t.Context(), genDb.GetGitHubSourceParams{
		ResourceID: workerID, EnvironmentID: env.ID,
	})
	if err != nil {
		t.Fatalf("the preview saved no source: %v", err)
	}
	if source.Branch != pullRequestBranch || source.AutoDeploy {
		t.Fatalf("preview source = %+v, want %s without push deploys", source, pullRequestBranch)
	}
	var commit string
	if err = f.pool.QueryRow(t.Context(),
		"SELECT git_commit FROM builds WHERE origin_environment_id = $1", env.ID).Scan(&commit); err != nil ||
		commit != pullRequestHead {
		t.Fatalf("preview build commit = %q (%v), want the pull request's head %s", commit, err, pullRequestHead)
	}
	var deployments int
	if err = f.pool.QueryRow(t.Context(), "SELECT count(*) FROM deployments WHERE environment_id = $1",
		env.ID).Scan(&deployments); err != nil || deployments != 1 {
		t.Fatalf("preview deployments = %d (%v), want 1", deployments, err)
	}

	f.closePullRequest(t)
	f.work(t)
	if _, found = f.preview(t); found {
		t.Fatal("the closed pull request kept its preview")
	}
}

func TestPullRequestPreviewSkipsForksAndDrafts(t *testing.T) {
	t.Parallel()
	for state, update := range map[string]func(*githubtest.PullRequest){
		"fork":                  func(pr *githubtest.PullRequest) { pr.HeadRepoID = acmeRepoID + 1 },
		"deleted fork":          func(pr *githubtest.PullRequest) { pr.HeadRepoID = 0 },
		"draft":                 func(pr *githubtest.PullRequest) { pr.Draft = true },
		"base without previews": nil,
	} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			f := newPullRequestFixture(t)
			f.work(t)
			if _, found := f.preview(t); !found {
				t.Fatal("the open pull request has no preview")
			}
			if update != nil {
				f.setPullRequest(t, update)
			} else {
				f.github.UpdateRepo(acmeRepo, func(repo *githubtest.Repo) {
					repo.Files[defaultBranch][previewFilePath] = planFileHeader + repoFileWorker
				})
			}
			f.work(t)
			if _, found := f.preview(t); found {
				t.Fatal("the pull request kept a preview")
			}
		})
	}
}

func TestPullRequestWebhookQueuesActionsThatChangeThePreview(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	push := &pushFixture{gitHubBuildFixture: nil, webhook: f.webhook}
	queued := func() int {
		var count int
		if err := f.pool.QueryRow(t.Context(), "SELECT count(*) FROM river_job WHERE kind = $1",
			PullRequestPreviewArgs{}.Kind()).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	labeled := pullRequestPayload("labeled", acmeRepo)
	if status := push.deliver(t, gitHubEventPullRequest, uuid.New(), labeled, pushSecret); status !=
		http.StatusNoContent || queued() != 0 {
		t.Fatalf("labeled: status %d, %d queued, want %d and none", status, queued(), http.StatusNoContent)
	}
	retitled := pullRequestPayload("edited", acmeRepo)
	if status := push.deliver(t, gitHubEventPullRequest, uuid.New(), retitled, pushSecret); status !=
		http.StatusNoContent || queued() != 0 {
		t.Fatalf("title edited: status %d, %d queued, want %d and none", status, queued(), http.StatusNoContent)
	}
	retargeted := pullRequestPayload("edited", acmeRepo)
	retargeted["changes"] = map[string]any{"base": map[string]any{"ref": map[string]any{"from": "develop"}}}
	if status := push.deliver(t, gitHubEventPullRequest, uuid.New(), retargeted, pushSecret); status !=
		http.StatusAccepted || queued() != 1 {
		t.Fatalf("base changed: status %d, %d queued, want %d and one", status, queued(), http.StatusAccepted)
	}
	if _, err := f.pool.Exec(t.Context(), "DELETE FROM river_job WHERE kind = $1",
		PullRequestPreviewArgs{}.Kind()); err != nil {
		t.Fatal(err)
	}
	delivery := uuid.New()
	for range 2 {
		push.deliver(t, gitHubEventPullRequest, delivery, pullRequestPayload("synchronize", acmeRepo), pushSecret)
	}
	if queued() != 1 {
		t.Fatalf("a synchronize delivered twice queued %d updates, want 1", queued())
	}
	var args PullRequestPreviewArgs
	var queue string
	if err := f.pool.QueryRow(t.Context(), "SELECT args, queue FROM river_job WHERE kind = $1",
		PullRequestPreviewArgs{}.Kind()).Scan(&args, &queue); err != nil {
		t.Fatal(err)
	}
	if args.Sender != pushLogin || queue != PullRequestPreviewQueue {
		t.Fatalf("queued update's sender = %q on queue %q, want %q on %q",
			args.Sender, queue, pushLogin, PullRequestPreviewQueue)
	}
	unpreviewed := pullRequestPayload("opened", "Acme/Unpreviewed")
	if status := push.deliver(t, gitHubEventPullRequest, uuid.New(), unpreviewed, pushSecret); status !=
		http.StatusNoContent || queued() != 1 {
		t.Fatalf("a repository no workspace previews: status %d, %d queued, want %d and no new one",
			status, queued(), http.StatusNoContent)
	}
	if status := push.deliver(t, gitHubEventPullRequest, uuid.New(), map[string]any{"action": "opened"},
		pushSecret); status != http.StatusBadRequest {
		t.Fatalf("a payload without a number answered %d, want %d", status, http.StatusBadRequest)
	}
}

func TestPullRequestPreviewOfAnotherRepositoryWithTheSameNumberIsRefused(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	f.work(t)
	base, err := f.queries.GetEnvironmentByID(t.Context(), f.envID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := reqctx.WithPrincipal(t.Context(), pullRequestPrincipal(f.workspaceID(t)))
	_, _, _, err = f.worker.Previews.ensurePreview(ctx, previewTarget{
		workspaceID: f.workspaceID(t),
		settings:    &locofile.Previews{Base: base.Slug},
		slug:        previewPR7,
		ref:         pullRequestBranch,
		repository:  "Acme/Api",
		pullRequest: new(int32(pullRequestNumber)),
	})
	if !errors.Is(err, errPreviewSlugTaken) {
		t.Fatalf("Acme/Api#7 in the workspace of Acme/Web#7's preview: err = %v, want errPreviewSlugTaken", err)
	}
}

const pullRequestExtra = `  extra:
    image: ghcr.io/acme/extra:1
    regions:
      us-ca-1: { cpu: 100m, memory: 64Mi, replicas: { min: 1, max: 1 } }
`

// pushHead moves pull request 7's head to a new commit whose loco.yaml is file.
func (f *pullRequestFixture) pushHead(t *testing.T, sha, file string) {
	t.Helper()
	f.github.UpdateRepo(acmeRepo, func(repo *githubtest.Repo) {
		repo.Branches[pullRequestBranch] = githubtest.Commit{SHA: sha, Message: "Move the head"}
		repo.Files[sha] = map[string]string{previewFilePath: file}
		pr := repo.PullRequests[pullRequestNumber]
		pr.HeadSHA = sha
		repo.PullRequests[pullRequestNumber] = pr
	})
}

func (f *pullRequestFixture) resourceExists(t *testing.T, slug string) bool {
	t.Helper()
	var count int
	if err := f.pool.QueryRow(t.Context(), "SELECT count(*) FROM resources WHERE workspace_id = $1 AND slug = $2",
		f.workspaceID(t), slug).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count == 1
}

func TestPullRequestPreviewDropsAServiceItsHeadNoLongerHas(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	base, err := f.queries.GetEnvironmentByID(t.Context(), f.envID)
	if err != nil {
		t.Fatal(err)
	}
	previews := "previews:\n  base: " + base.Slug + "\n"
	f.pushHead(t, "8888888888888888888888888888888888888888", planFileHeader+repoFileWorker+pullRequestExtra+previews)
	f.work(t)
	if !f.resourceExists(t, "extra") {
		t.Fatal("the preview did not create the head's extra service")
	}

	f.pushHead(t, "9999999999999999999999999999999999999999", planFileHeader+repoFileWorker+previews)
	f.work(t)
	if f.resourceExists(t, "extra") {
		t.Fatal("the extra service only the preview ran outlived the commit that dropped it")
	}
	if _, saved := f.source(t); !saved {
		t.Fatal("the base environment lost the worker's source")
	}
}

// movingResolver resolves each image to a new digest every time, as a tag pushed between a plan
// and its apply does.
type movingResolver struct {
	mu    sync.Mutex
	calls int
}

func (m *movingResolver) Resolve(context.Context, name.Reference) (imageresolver.Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	return imageresolver.Result{Digest: fmt.Sprintf("sha256:%064x", m.calls)}, nil
}

func TestPullRequestPreviewRetriesAnApplyThePlanRacedWith(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	base, err := f.queries.GetEnvironmentByID(t.Context(), f.envID)
	if err != nil {
		t.Fatal(err)
	}
	f.pushHead(t, "8888888888888888888888888888888888888888",
		planFileHeader+repoFileWorker+pullRequestExtra+"previews:\n  base: "+base.Slug+"\n")
	f.server.resolver = &movingResolver{}
	job := &river.Job[PullRequestPreviewArgs]{Args: PullRequestPreviewArgs{
		OrgID: f.tenant.orgID, InstallationID: acmeInstallation, Repository: acmeRepo, PullRequest: pullRequestNumber,
	}}
	err = f.worker.Work(rivertest.WorkContext(t.Context(), f.server.jobs), job)
	if !errors.Is(err, errImagesMoved) {
		t.Fatalf("Work = %v, want the moved images returned for River to retry", err)
	}
}

func TestPullRequestPreviewUpdatesOfOnePullRequestRunOneAtATime(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	holder, lock := f.holdPullRequestLock(t)
	done := make(chan error, 1)
	go func() { done <- f.tryWork(t.Context(), pushLogin) }()
	select {
	case err := <-done:
		t.Fatalf("the update ran (%v) while another update of the pull request held its lock", err)
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := holder.Exec(t.Context(), "SELECT pg_advisory_unlock($1::int, hashtext($2::text))",
		lock.Class, lock.Key); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("work the pull request: %v", err)
	}
	if _, found := f.preview(t); !found {
		t.Fatal("the update that waited made no preview")
	}
}

// pullRequestPayload is GitHub's delivery of the action on pull request 7 of the repository.
func pullRequestPayload(action, repository string) map[string]any {
	return map[string]any{
		"action": action, "number": pullRequestNumber,
		"repository":   map[string]any{"full_name": repository},
		"installation": map[string]any{"id": acmeInstallation},
		"sender":       map[string]any{"login": pushLogin},
	}
}

const testDashboardURL = "https://dashboard.loco.test"

func TestPullRequestPreviewCommentSaysWhereThePreviewRunsOrWhyNot(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	f.worker.webURL = testDashboardURL
	base, err := f.queries.GetEnvironmentByID(t.Context(), f.envID)
	if err != nil {
		t.Fatal(err)
	}
	previews := "previews:\n  base: " + base.Slug + "\n"
	worker := strings.Replace(
		repoFileWorker,
		"    port: 8080\n",
		"    port: 8080\n    domains: [worker.loco.test]\n",
		1,
	)
	// A preview serves the domains of its base.
	f.apply(t, planFileHeader+worker, nil)
	comment := func() string {
		t.Helper()
		comments := f.github.Comments(acmeRepo, pullRequestNumber)
		if len(comments) != 1 || comments[0].Author != githubtest.AppLogin {
			t.Fatalf("comments = %+v, want the app's one", comments)
		}
		body, found := strings.CutPrefix(comments[0].Body, previewCommentMarker(f.tenant.orgID)+"\n")
		if !found {
			t.Fatalf("comment %q does not start with the marker", comments[0].Body)
		}
		return body
	}

	f.pushHead(t, "9999999999999999999999999999999999999999", planFileHeader+worker+previews)
	f.work(t)
	link := fmt.Sprintf("[Open in Loco](https://dashboard.loco.test/org/%s/wks/%s/resources?env=%s)",
		f.tenant.orgID, f.workspaceID(t), previewPR7)
	want := "**Loco preview** of `9999999`\n\n- Deploying to https://worker-pr-7.loco.test · " + link
	if got := comment(); got != want {
		t.Fatalf("comment = %q, want %q", got, want)
	}

	f.pushHead(t, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "version: 1\nservices: [\n")
	f.work(t)
	want = "**Loco preview** of `aaaaaaa`\n\n- Not deployed: `" + publicInvalidLocofile + "` · " + link
	if got := comment(); got != want {
		t.Fatalf("comment of a refused head = %q, want %q", got, want)
	}

	f.closePullRequest(t)
	f.work(t)
	if got := comment(); got != "**Loco preview** deleted: the pull request is closed." {
		t.Fatalf("comment of the closed pull request = %q", got)
	}
}

func TestPullRequestWithoutPreviewsGetsNoComment(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	f.setPullRequest(t, func(pr *githubtest.PullRequest) { pr.Draft = true })
	f.work(t)
	if comments := f.github.Comments(acmeRepo, pullRequestNumber); len(comments) != 0 {
		t.Fatalf("a draft that never had a preview got comments %+v", comments)
	}
}

// holdPullRequestLock takes pull request 7's preview lock on a connection the test holds.
func (f *pullRequestFixture) holdPullRequestLock(
	t *testing.T,
) (*pgxpool.Conn, genDb.LockPullRequestPreviewsParams) {
	t.Helper()
	holder, err := f.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(holder.Release)
	lock := genDb.LockPullRequestPreviewsParams{
		Class: advisorylock.PullRequestPreview, Key: previewLockKey(PullRequestPreviewArgs{
			OrgID: f.tenant.orgID, Repository: acmeRepo, PullRequest: pullRequestNumber,
		}),
	}
	if err = genDb.New(holder).LockPullRequestPreviews(t.Context(), lock); err != nil {
		t.Fatal(err)
	}
	return holder, lock
}

func TestPullRequestPreviewStopsWaitingForTheLockAtTheJobDeadline(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	// The session pool main gives the worker sets no statement timeout, so only the deadline ends the wait.
	sessions, err := db.NewSessionPool(t.Context(), f.pool.Config().ConnConfig, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sessions.Close)
	f.worker.sessions = sessions
	f.holdPullRequestLock(t)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f.tryWork(ctx, pushLogin) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the update ran while another update of the pull request held its lock")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the update kept waiting for the lock past its job's deadline")
	}
}

func TestPullRequestPreviewOfARepositoryNoWorkspacePreviewsCallsNoGitHub(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	before := len(f.github.Grants())
	job := &river.Job[PullRequestPreviewArgs]{Args: PullRequestPreviewArgs{
		OrgID: f.tenant.orgID, InstallationID: acmeInstallation, Repository: "Acme/Unpreviewed",
		PullRequest: 1, Sender: pushLogin,
	}}
	if err := f.worker.Work(rivertest.WorkContext(t.Context(), f.server.jobs), job); err != nil {
		t.Fatalf("work a pull request of a repository no workspace previews: %v", err)
	}
	if grants := f.github.Grants()[before:]; len(grants) > 0 {
		t.Fatalf("GitHub tokens minted for a repository no workspace previews: %v", grants)
	}
}

func TestPullRequestPreviewKeepsPreviewsWhenTheBaseFileIsInvalid(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	f.work(t)
	f.github.UpdateRepo(acmeRepo, func(repo *githubtest.Repo) {
		repo.Files[defaultBranch][previewFilePath] = "version: [\n"
	})
	err := f.tryWork(t.Context(), pushLogin)
	if _, canceled := errors.AsType[*rivertype.JobCancelError](err); !canceled {
		t.Fatalf("Work = %v, want the job canceled", err)
	}
	if _, found := f.preview(t); !found {
		t.Fatal("an invalid loco.yaml on the base branch deleted the pull request's preview")
	}
}

func TestPullRequestPreviewRefusesAHeadWithoutAReadableFile(t *testing.T) {
	t.Parallel()
	const head = "8888888888888888888888888888888888888888"
	for kind, files := range map[string]map[string]string{
		"no file":   {},
		"over 1 MB": {previewFilePath: strings.Repeat("#", githubtest.MaxFileContentBytes+1)},
		"directory": {previewFilePath + "/services.yaml": "services: {}\n"},
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			f := newPullRequestFixture(t)
			f.work(t)
			f.github.UpdateRepo(acmeRepo, func(repo *githubtest.Repo) { repo.Files[head] = files })
			f.setPullRequest(t, func(pr *githubtest.PullRequest) { pr.HeadSHA = head })
			if err := f.tryWork(t.Context(), pushLogin); err != nil {
				t.Fatalf("Work = %v, want the refusal logged and the job ended", err)
			}
			if _, found := f.preview(t); !found {
				t.Fatal("a head without a readable loco.yaml deleted the preview of the head before it")
			}
			comments := f.github.Comments(acmeRepo, pullRequestNumber)
			if len(comments) != 1 || !strings.Contains(comments[0].Body, "- Not deployed: `the ") {
				t.Fatalf("comments = %+v, want the app's one saying why the head is not deployed", comments)
			}
		})
	}
}

func TestPullRequestPreviewLeavesAMovedBaseBeforeReadingTheHead(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	f.work(t)
	const otherBase = "production"
	f.cloneWorkspaceBuildingTheWorker(t, otherBase)
	const head = "8888888888888888888888888888888888888888"
	f.github.UpdateRepo(acmeRepo, func(repo *githubtest.Repo) {
		repo.Files[defaultBranch][previewFilePath] = planFileHeader + repoFileWorker + "previews:\n  base: " +
			otherBase + "\n"
		repo.Files[head] = map[string]string{}
	})
	f.setPullRequest(t, func(pr *githubtest.PullRequest) { pr.HeadSHA = head })
	if err := f.tryWork(t.Context(), pushLogin); err != nil {
		t.Fatalf("Work = %v, want the refusal logged and the job ended", err)
	}
	if _, found := f.preview(t); found {
		t.Fatal("the preview in the workspace the base no longer names outlived a head without a loco.yaml")
	}
}

func TestPullRequestPreviewRecordsTheEventsSender(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	const sender = "pushing-reviewer"
	if err := f.tryWork(t.Context(), sender); err != nil {
		t.Fatal(err)
	}
	env, found := f.preview(t)
	if !found {
		t.Fatal("the open pull request has no preview")
	}
	var principal string
	if err := f.pool.QueryRow(t.Context(), `SELECT a.principal_name FROM deployments d
		JOIN audit_log a ON a.id = d.requested_by_audit_id WHERE d.environment_id = $1`, env.ID,
	).Scan(&principal); err != nil {
		t.Fatal(err)
	}
	if principal != sender {
		t.Fatalf("preview deployment requested by %q, want the event's sender %q, not the author %q",
			principal, sender, pushLogin)
	}
}

func TestPullRequestPreviewFollowsARenamedHeadBranch(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	f.work(t)
	const renamed = "feature/checkout-v2"
	f.setPullRequest(t, func(pr *githubtest.PullRequest) { pr.HeadRef = renamed })
	f.work(t)
	env, found := f.preview(t)
	if !found {
		t.Fatal("the pull request lost its preview when its branch was renamed")
	}
	preview, err := f.queries.GetPreview(t.Context(), env.ID)
	if err != nil {
		t.Fatal(err)
	}
	if preview.GitRef != renamed {
		t.Fatalf("preview ref = %q, want the renamed branch %q", preview.GitRef, renamed)
	}
}

func TestPullRequestPreviewRefusedBeforeItExistsHasNoDashboardLink(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	f.worker.webURL = testDashboardURL
	counts := limits.Defaults()
	limits.PreviewsPerWorkspace.Set(counts, 1)
	f.worker.Previews = NewPreviewServer(f.pool, f.queries, counts, f.worker.Previews.secrets)
	base, err := f.queries.GetEnvironmentByID(t.Context(), f.envID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := reqctx.WithPrincipal(t.Context(), pullRequestPrincipal(f.workspaceID(t)))
	if _, _, _, err = f.worker.Previews.ensurePreview(ctx, previewTarget{
		workspaceID: f.workspaceID(t), settings: &locofile.Previews{Base: base.Slug},
		slug: refPreviewSlug("feature/other"), ref: "feature/other",
	}); err != nil {
		t.Fatal(err)
	}
	f.work(t)
	if _, found := f.preview(t); found {
		t.Fatal("a workspace at its preview limit got a preview")
	}
	comments := f.github.Comments(acmeRepo, pullRequestNumber)
	if len(comments) != 1 {
		t.Fatalf("comments = %+v, want the app's one", comments)
	}
	if body := comments[0].Body; !strings.Contains(body, "Not deployed: ") || strings.Contains(body, "Open in Loco") {
		t.Fatalf("comment = %q, want the refusal without a link to a preview that does not exist", body)
	}
}

func TestPullRequestPreviewCommentQuotesTheRefusal(t *testing.T) {
	t.Parallel()
	for refusal, wantLine := range map[string]string{
		"@octocat *bold* [link](https://x.test)": "- Not deployed: `@octocat *bold* [link](https://x.test)`",
		"name `web` taken":                       "- Not deployed: ``name `web` taken``",
		"`web`":                                  "- Not deployed: `` `web` ``",
		"two\n\nlines":                           "- Not deployed: `two  lines`",
		" ":                                      "- Not deployed",
		"\r\n":                                   "- Not deployed",
	} {
		got := deployedComment("1234567890", []previewOutcome{{refusal: refusal}})
		if !strings.HasSuffix(got, wantLine) {
			t.Errorf("comment of refusal %q = %q, want it to end %q", refusal, got, wantLine)
		}
	}
}

func TestPullRequestPreviewCommentSaysDeletedOnCloseAfterThePreviewExpired(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	f.work(t)
	env, found := f.preview(t)
	if !found {
		t.Fatal("the open pull request has no preview")
	}
	ctx := reqctx.WithPrincipal(t.Context(), pullRequestPrincipal(f.workspaceID(t)))
	if err := inTx(ctx, f.pool, func(tx pgx.Tx) error {
		return tearDownPreview(ctx, tx, f.worker.Purges, env, audit.Record)
	}); err != nil {
		t.Fatal(err)
	}
	f.closePullRequest(t)
	f.work(t)
	comments := f.github.Comments(acmeRepo, pullRequestNumber)
	if len(comments) != 1 || !strings.HasSuffix(comments[0].Body, "deleted: the pull request is closed.") {
		t.Fatalf("comments = %+v, want the app's one saying the closed pull request's preview is deleted", comments)
	}
}

func TestPullRequestPreviewEndsWhenAnotherEnvironmentHoldsItsSlug(t *testing.T) {
	t.Parallel()
	for holder, take := range map[string]func(*testing.T, *pullRequestFixture){
		"standard environment": func(t *testing.T, f *pullRequestFixture) {
			t.Helper()
			if _, err := f.pool.Exec(t.Context(), `INSERT INTO environments (workspace_id, slug, name, created_by)
				SELECT workspace_id, $2, $2, created_by FROM environments WHERE id = $1`, f.envID, previewPR7); err != nil {
				t.Fatal(err)
			}
		},
		"another repository's preview": func(t *testing.T, f *pullRequestFixture) {
			t.Helper()
			base, err := f.queries.GetEnvironmentByID(t.Context(), f.envID)
			if err != nil {
				t.Fatal(err)
			}
			ctx := reqctx.WithPrincipal(t.Context(), pullRequestPrincipal(f.workspaceID(t)))
			if _, _, _, err = f.worker.Previews.ensurePreview(ctx, previewTarget{
				workspaceID: f.workspaceID(t), settings: &locofile.Previews{Base: base.Slug},
				slug: previewPR7, ref: pullRequestBranch, repository: "Acme/Api",
				pullRequest: new(int32(pullRequestNumber)),
			}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(holder, func(t *testing.T) {
			t.Parallel()
			f := newPullRequestFixture(t)
			take(t, f)
			if err := f.tryWork(t.Context(), pushLogin); err != nil {
				t.Fatalf("Work = %v, want the refusal logged and the job ended", err)
			}
			comments := f.github.Comments(acmeRepo, pullRequestNumber)
			if len(comments) != 1 || !strings.Contains(comments[0].Body, "Not deployed: `") {
				t.Fatalf("comments = %+v, want the app's one saying why the preview was not deployed", comments)
			}
		})
	}
}

// cloneWorkspaceBuildingTheWorker makes a second workspace of the fixture's organization whose
// standard environment slug runs the worker from Acme/Web, and returns the workspace.
func (f *pullRequestFixture) cloneWorkspaceBuildingTheWorker(t *testing.T, slug string) uuid.UUID {
	t.Helper()
	return f.cloneWorkspaceInto(t, f.tenant.orgID, slug)
}

// cloneWorkspaceInto is cloneWorkspaceBuildingTheWorker in the organization, which must be
// connected to the fixture's installation.
func (f *pullRequestFixture) cloneWorkspaceInto(t *testing.T, orgID uuid.UUID, slug string) uuid.UUID {
	t.Helper()
	var workspaceID uuid.UUID
	err := f.pool.QueryRow(t.Context(), `
		WITH ws AS (
			INSERT INTO workspaces (org_id, name, created_by)
			SELECT $5, name || '-b', created_by FROM workspaces WHERE id = $1 RETURNING id
		), env AS (
			INSERT INTO environments (workspace_id, slug, name, created_by)
			SELECT ws.id, $3, $3, e.created_by FROM ws, environments e WHERE e.id = $2 RETURNING id, workspace_id
		), res AS (
			INSERT INTO resources (workspace_id, slug, name, type, description, created_by)
			SELECT env.workspace_id, r.slug, r.name, r.type, r.description, r.created_by
			FROM env, resources r WHERE r.workspace_id = $1 AND r.slug = $4 RETURNING id, workspace_id
		), re AS (
			INSERT INTO resource_environments (resource_id, environment_id, workspace_id, spec, spec_version)
			SELECT res.id, env.id, res.workspace_id, x.spec, x.spec_version
			FROM res, env, resource_environments x JOIN resources r ON r.id = x.resource_id
			WHERE x.environment_id = $2 AND r.slug = $4 RETURNING resource_id, environment_id
		)
		INSERT INTO github_sources (resource_id, environment_id, org_id, installation_id, repository, branch, folder)
		SELECT re.resource_id, re.environment_id, $5, s.installation_id, s.repository, s.branch, s.folder
		FROM re, github_sources s JOIN resources r ON r.id = s.resource_id
		WHERE s.environment_id = $2 AND r.slug = $4
		RETURNING (SELECT workspace_id FROM res)`,
		f.workspaceID(t), f.envID, slug, applyWorker, orgID).Scan(&workspaceID)
	if err != nil {
		t.Fatalf("clone the workspace: %v", err)
	}
	return workspaceID
}

func TestPullRequestPreviewLeavesAWorkspaceTheBaseNoLongerNames(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	f.work(t)
	if _, found := f.preview(t); !found {
		t.Fatal("the open pull request has no preview under the first base")
	}
	const otherBase = "production"
	other := f.cloneWorkspaceBuildingTheWorker(t, otherBase)
	f.github.UpdateRepo(acmeRepo, func(repo *githubtest.Repo) {
		repo.Files[defaultBranch][previewFilePath] = planFileHeader + repoFileWorker + "previews:\n  base: " +
			otherBase + "\n"
	})
	if err := f.tryWork(t.Context(), pushLogin); err != nil {
		t.Logf("the preview under the new base: %v", err)
	}
	if _, found := f.preview(t); found {
		t.Fatal("the preview in the workspace the base no longer names outlived the base's change")
	}
	var previews int
	if err := f.pool.QueryRow(t.Context(), "SELECT count(*) FROM preview_environments WHERE workspace_id = $1",
		other).Scan(&previews); err != nil || previews != 1 {
		t.Fatalf("previews in the new base's workspace = %d (%v), want 1", previews, err)
	}
	comments := f.github.Comments(acmeRepo, pullRequestNumber)
	if len(comments) != 1 || strings.Contains(comments[0].Body, "deleted") {
		t.Fatalf("comments = %+v, want the app's one on the preview under the new base", comments)
	}
}

func TestPullRequestPreviewCommentSaysDeletedWhenNoWorkspaceHasTheBase(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	f.work(t)
	f.github.UpdateRepo(acmeRepo, func(repo *githubtest.Repo) {
		repo.Files[defaultBranch][previewFilePath] = planFileHeader + repoFileWorker + "previews:\n  base: nowhere\n"
	})
	f.work(t)
	if _, found := f.preview(t); found {
		t.Fatal("the preview outlived a base no workspace has")
	}
	comments := f.github.Comments(acmeRepo, pullRequestNumber)
	if want := "deleted: no workspace has the environment nowhere the loco.yaml of " + defaultBranch +
		" names as the base."; len(comments) != 1 || !strings.HasSuffix(comments[0].Body, want) {
		t.Fatalf("comments = %+v, want the app's one ending %q", comments, want)
	}
}

// workspaceRacingResolver moves the images of the plans one workspace applies, and keeps every
// other workspace's.
type workspaceRacingResolver struct {
	workspace uuid.UUID
	moving    movingResolver
}

func (r *workspaceRacingResolver) Resolve(ctx context.Context, ref name.Reference) (imageresolver.Result, error) {
	principal, _ := reqctx.PrincipalFrom(ctx)
	for _, scope := range principal.Scopes {
		if scope.EntityID == r.workspace {
			return r.moving.Resolve(ctx, ref)
		}
	}
	return imageresolver.Result{Digest: testDigest}, nil
}

func TestPullRequestPreviewCommentKeepsTheDoneWorkspacesWhenOneRetries(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	base, err := f.queries.GetEnvironmentByID(t.Context(), f.envID)
	if err != nil {
		t.Fatal(err)
	}
	f.pushHead(t, "8888888888888888888888888888888888888888",
		planFileHeader+repoFileWorker+pullRequestExtra+"previews:\n  base: "+base.Slug+"\n")
	// Workspaces update in the order of their IDs, so the later one races.
	racing := slices.MaxFunc([]uuid.UUID{f.workspaceID(t), f.cloneWorkspaceBuildingTheWorker(t, base.Slug)},
		func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	f.server.resolver = &workspaceRacingResolver{workspace: racing}
	if err = f.tryWork(t.Context(), pushLogin); !errors.Is(err, errImagesMoved) {
		t.Fatalf("Work = %v, want the moved images returned for River to retry", err)
	}
	comments := f.github.Comments(acmeRepo, pullRequestNumber)
	if len(comments) != 1 || strings.Count(comments[0].Body, "\n- ") != 1 ||
		!strings.Contains(comments[0].Body, "- Deploying") {
		t.Fatalf("comments = %+v, want the app's one on the workspace that deployed", comments)
	}
}

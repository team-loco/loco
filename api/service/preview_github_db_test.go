package service

import (
	"errors"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertest"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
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
			BaseRef: defaultBranch, Author: pushLogin,
		}}
	})
	worker := NewPullRequestPreviewWorker(f.pool, f.queries, f.server.github)
	worker.Previews = NewPreviewServer(f.pool, f.queries, limits.Defaults(), nil)
	worker.Plans, worker.Purges = f.server, mustPurgeQueue(f.pool)
	return &pullRequestFixture{
		repoPlanFixture: f,
		webhook:         NewGitHubWebhook(f.pool, f.queries, f.server.jobs, pushSecret),
		worker:          worker,
	}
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
	job := &river.Job[PullRequestPreviewArgs]{Args: PullRequestPreviewArgs{
		InstallationID: acmeInstallation, Repository: acmeRepo, PullRequest: pullRequestNumber,
	}}
	if err := f.worker.Work(rivertest.WorkContext(t.Context(), f.server.jobs), job); err != nil {
		t.Fatalf("work the pull request: %v", err)
	}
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

	f.setPullRequest(t, func(pr *githubtest.PullRequest) { pr.State = "closed" })
	f.work(t)
	if _, found = f.preview(t); found {
		t.Fatal("the closed pull request kept its preview")
	}
}

func TestPullRequestPreviewSkipsForksAndDrafts(t *testing.T) {
	t.Parallel()
	for name, update := range map[string]func(*githubtest.PullRequest){
		"fork":                  func(pr *githubtest.PullRequest) { pr.HeadRepoID = acmeRepoID + 1 },
		"deleted fork":          func(pr *githubtest.PullRequest) { pr.HeadRepoID = 0 },
		"draft":                 func(pr *githubtest.PullRequest) { pr.Draft = true },
		"base without previews": nil,
	} {
		t.Run(name, func(t *testing.T) {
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
	payload := func(action string) map[string]any {
		return map[string]any{
			"action": action, "number": pullRequestNumber,
			"repository":   map[string]any{"full_name": acmeRepo},
			"installation": map[string]any{"id": acmeInstallation},
		}
	}
	if status := push.deliver(t, gitHubEventPullRequest, uuid.New(), payload("labeled"), pushSecret); status !=
		http.StatusNoContent || queued() != 0 {
		t.Fatalf("labeled: status %d, %d queued, want %d and none", status, queued(), http.StatusNoContent)
	}
	delivery := uuid.New()
	for range 2 {
		push.deliver(t, gitHubEventPullRequest, delivery, payload("synchronize"), pushSecret)
	}
	if queued() != 1 {
		t.Fatalf("a synchronize delivered twice queued %d updates, want 1", queued())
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

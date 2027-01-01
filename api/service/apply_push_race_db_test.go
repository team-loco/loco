package service

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertest"
	"github.com/riverqueue/river/rivertype"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/githubapp"
	"github.com/team-loco/loco/api/pkg/sourcebucket/sourcebuckettest"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
)

// racePushSHA is a commit pushed to the branch the worker's saved source tracks.
const racePushSHA = "4444444444444444444444444444444444444444"

// applyPushRace is a worker running from a build of Acme/Web main, with auto-deploy on, that an
// apply and a push both build.
type applyPushRace struct {
	*repoPlanFixture
	file   string
	pushes *GitHubPushWorker
}

func newApplyPushRace(t *testing.T) *applyPushRace {
	t.Helper()
	f := newRepoPlanFixture(t)
	file := planFileHeader + repoFileWorker
	f.apply(t, file, nil)
	buildID := f.addSucceededBuild(t, applyWorker, railpackBuild, sourceFolder)
	f.apply(t, file, &planv1.ApplyRequest{Builds: map[string]string{applyWorker: buildID.String()}})
	f.finishRollouts(t)
	deployments := NewDeploymentServer(f.pool, f.queries, &fakeResolver{digest: testDigest}, testRegistryHost,
		testServiceDefaults(), testClusterSilentAfter, testMaxPlacementBytes, limits.Defaults(), nil)
	return &applyPushRace{
		repoPlanFixture: f,
		file:            file,
		pushes:          NewGitHubPushWorker(f.pool, f.server.builds.config, limits.Defaults(), deployments),
	}
}

// applyBuild applies the file with a repository build of the worker and returns the build's ID.
func (r *applyPushRace) applyBuild(t *testing.T) uuid.UUID {
	t.Helper()
	resp := r.apply(t, r.file, &planv1.ApplyRequest{RepositoryBuilds: []string{applyWorker}})
	return uuid.MustParse(resp.GetBuilds()[0].GetBuildId())
}

// queuePush queues a push deploy of the branch as the webhook does.
func (r *applyPushRace) queuePush(t *testing.T) {
	t.Helper()
	res, _ := r.resourceByName(t, applyWorker)
	if _, err := r.server.jobs.Insert(t.Context(), GitHubPushArgs{
		ResourceID: res.ID, EnvironmentID: r.envID, Repository: acmeRepo, Branch: defaultBranch,
		Commit: racePushSHA, Message: shipIt, Pusher: acmeLogin,
	}, &river.InsertOpts{MaxAttempts: gitHubPushAttempts}); err != nil {
		t.Fatalf("queue push: %v", err)
	}
}

// runPush runs the queued push deploy as River does.
func (r *applyPushRace) runPush(t *testing.T) {
	t.Helper()
	job := &river.Job[GitHubPushArgs]{JobRow: &rivertype.JobRow{
		Attempt: 1, MaxAttempts: gitHubPushAttempts, State: rivertype.JobStateRunning,
	}}
	var raw []byte
	if err := r.pool.QueryRow(t.Context(),
		"UPDATE river_job SET state = 'running', attempt = 1 WHERE kind = $1 RETURNING id, created_at, args",
		GitHubPushArgs{}.Kind()).Scan(&job.ID, &job.CreatedAt, &raw); err != nil {
		t.Fatalf("read push job: %v", err)
	}
	if err := json.Unmarshal(raw, &job.Args); err != nil {
		t.Fatal(err)
	}
	if err := r.pushes.Work(rivertest.WorkContext(t.Context(), r.server.jobs), job); err != nil {
		t.Fatalf("work push: %v", err)
	}
}

// pushBuilds returns the builds of the pushed commit.
func (r *applyPushRace) pushBuilds(t *testing.T) []uuid.UUID {
	t.Helper()
	var ids []uuid.UUID
	rows, err := r.pool.Query(t.Context(), "SELECT id FROM builds WHERE git_commit = $1", racePushSHA)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		if err = rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

func (r *applyPushRace) buildStatus(t *testing.T, id uuid.UUID) genDb.BuildStatus {
	t.Helper()
	build, err := r.queries.GetBuildByID(t.Context(), id)
	if err != nil {
		t.Fatalf("get build: %v", err)
	}
	return build.Status
}

func TestApplyBuildSupersedesAPushQueuedBeforeIt(t *testing.T) {
	t.Parallel()
	r := newApplyPushRace(t)

	r.queuePush(t)
	applied := r.applyBuild(t)
	r.runPush(t)

	if pushed := r.pushBuilds(t); len(pushed) != 0 {
		t.Fatalf("push builds = %v, want none after the apply's newer build", pushed)
	}
	if status := r.buildStatus(t, applied); status != genDb.BuildStatusAwaitingUpload {
		t.Fatalf("apply build status = %s, want it still awaiting its download", status)
	}
}

func TestPushArrivingWhileAnApplyReadsTheBranchSupersedesItsBuild(t *testing.T) {
	t.Parallel()
	r := newApplyPushRace(t)
	// The plan reads the branch first, then the apply.
	reads := 0
	r.github.OnBranch = func() {
		if reads++; reads == 2 {
			r.queuePush(t)
		}
	}

	r.applyBuild(t)
	r.runPush(t)

	if pushed := r.pushBuilds(t); len(pushed) != 1 {
		t.Fatalf("push builds = %v, want one, newer than the commit the apply read", pushed)
	}
}

func TestPushYieldsToARollbackMadeAfterIt(t *testing.T) {
	t.Parallel()
	r := newApplyPushRace(t)
	res, _ := r.resourceByName(t, applyWorker)
	var earlier uuid.UUID
	if err := r.pool.QueryRow(t.Context(),
		"SELECT id FROM deployments WHERE resource_id = $1 ORDER BY created_at DESC LIMIT 1", res.ID,
	).Scan(&earlier); err != nil {
		t.Fatal(err)
	}
	buildID := r.addSucceededBuild(t, applyWorker, railpackBuild, sourceFolder)
	r.apply(t, r.file, &planv1.ApplyRequest{Builds: map[string]string{applyWorker: buildID.String()}})
	r.finishRollouts(t)

	r.queuePush(t)
	if _, err := deployRequest(t, r.deployFixture, &deploymentv1.CreateDeploymentRequest{
		ResourceId: res.ID.String(), EnvironmentId: r.envID.String(),
		SourceDeploymentId: earlier.String(),
		Trigger:            deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_ROLLBACK,
	}, r.adminScopes(t)...); err != nil {
		t.Fatalf("roll back: %v", err)
	}
	// Pruning the history deletes the deployment a rollback returned to.
	if _, err := r.pool.Exec(t.Context(),
		"UPDATE deployment_requests SET source_deployment_id = NULL WHERE trigger = 'rollback'"); err != nil {
		t.Fatal(err)
	}
	r.runPush(t)

	if pushed := r.pushBuilds(t); len(pushed) != 0 {
		t.Fatalf("push builds = %v, want none after the rollback", pushed)
	}
}

func TestPushSupersedesAnOlderBuildDeployedAfterIt(t *testing.T) {
	t.Parallel()
	r := newApplyPushRace(t)
	buildID := r.addSucceededBuild(t, applyWorker, railpackBuild, sourceFolder)
	r.queuePush(t)
	r.apply(t, r.file, &planv1.ApplyRequest{Builds: map[string]string{applyWorker: buildID.String()}})
	r.runPush(t)

	if pushed := r.pushBuilds(t); len(pushed) != 1 {
		t.Fatalf("push builds = %v, want one, newer than the build the apply deployed", pushed)
	}
}

func TestPushQueuedAfterAnApplySupersedesItsBuild(t *testing.T) {
	t.Parallel()
	r := newApplyPushRace(t)

	applied := r.applyBuild(t)
	r.queuePush(t)
	r.runPush(t)

	pushed := r.pushBuilds(t)
	if len(pushed) != 1 {
		t.Fatalf("push builds = %v, want one", pushed)
	}
	downloads := NewGitHubSourceWorker(r.pool, r.queries, githubapp.New(fakeConfig(r.github), http.DefaultClient),
		sourcebuckettest.New(), r.server.builds.config, r.server.builds.counts)
	job := &river.Job[GitHubSourceArgs]{
		JobRow: &rivertype.JobRow{Attempt: 1, MaxAttempts: GitHubSourceAttempts},
		Args:   GitHubSourceArgs{BuildID: applied, InstallationID: acmeInstallation},
	}
	if err := downloads.Work(t.Context(), job); err != nil {
		t.Fatalf("download the apply's build: %v", err)
	}
	if status := r.buildStatus(t, applied); status != genDb.BuildStatusCanceled {
		t.Fatalf("apply build status = %s, want canceled by the newer push build", status)
	}
	if status := r.buildStatus(t, pushed[0]); status != genDb.BuildStatusAwaitingUpload {
		t.Fatalf("push build status = %s, want it awaiting its download", status)
	}
}

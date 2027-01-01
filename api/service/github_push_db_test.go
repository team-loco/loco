package service

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertest"
	"github.com/riverqueue/river/rivertype"

	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const (
	pushSecret = "push-secret"
	pushSHA    = "3333333333333333333333333333333333333333"
	pushLogin  = "octocat"
)

type pushFixture struct {
	*gitHubBuildFixture
	webhook *GitHubWebhook
	worker  *GitHubPushWorker
}

// newPushFixture is a service running in the fixture's environment from an image, whose saved
// source tracks main of Acme/Web with auto-deploy on.
func newPushFixture(t *testing.T) *pushFixture {
	t.Helper()
	return pushFixtureRunning(t, newGitHubBuildFixture(t), imageService(), nil)
}

// pushFixtureRunning is newPushFixture on f with the service running the spec, deployed by a caller with extra scopes.
func pushFixtureRunning(
	t *testing.T, f *gitHubBuildFixture, running *deploymentv1.ServiceDeploymentSpec, extra []genDb.EntityScope,
) *pushFixture {
	t.Helper()
	seedDeployment(t, f.deployFixture, sameRegionSpec)
	if _, err := deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
		ResourceId:    f.resourceID.String(),
		Regions:       []string{testRegion},
		EnvironmentId: f.envID.String(),
		Spec:          &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: running}},
	}, extra...); err != nil {
		t.Fatalf("deploy the running version: %v", err)
	}
	f.finishRollouts(t)
	f.saveSource(t, ".", nil)
	deployments := NewDeploymentServer(
		f.pool,
		f.queries,
		&fakeResolver{digest: testDigest, entrypoint: testEntrypoint, cmd: testCmd},
		testRegistryHost,
		testServiceDefaults(),
		testClusterSilentAfter,
		testMaxPlacementBytes,
		limits.Defaults(),
		nil,
	)
	return &pushFixture{
		gitHubBuildFixture: f,
		webhook:            NewGitHubWebhook(f.pool, f.queries, f.server.jobs, pushSecret),
		worker:             NewGitHubPushWorker(f.pool, f.server.config, limits.Defaults(), deployments),
	}
}

func pushPayload(ref string) map[string]any {
	return map[string]any{
		"ref":          ref,
		"after":        pushSHA,
		"deleted":      false,
		"head_commit":  map[string]any{"message": "Fix the header\n\nLonger text"},
		"repository":   map[string]any{"full_name": githubBuildRepo},
		"installation": map[string]any{"id": githubBuildInstallation},
		"sender":       map[string]any{"login": pushLogin},
	}
}

// deliver posts the payload as GitHub delivers an event, signed with secret, and returns the status.
func (f *pushFixture) deliver(
	t *testing.T, event string, delivery uuid.UUID, payload map[string]any, secret string,
) int {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, GitHubWebhookPath, bytes.NewReader(body))
	req.Header.Set("X-Github-Event", event)
	req.Header.Set("X-Github-Delivery", delivery.String())
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	rec := httptest.NewRecorder()
	f.webhook.ServeHTTP(rec, req)
	return rec.Code
}

func (f *pushFixture) push(t *testing.T, payload map[string]any) int {
	t.Helper()
	return f.deliver(t, gitHubEventPush, uuid.New(), payload, pushSecret)
}

// queuedJobs returns the push deploys the webhook queued.
func (f *pushFixture) queuedJobs(t *testing.T) []*river.Job[GitHubPushArgs] {
	t.Helper()
	rows, err := f.pool.Query(t.Context(), "SELECT id, created_at, args FROM river_job WHERE kind = $1 ORDER BY id",
		GitHubPushArgs{}.Kind())
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var queued []*river.Job[GitHubPushArgs]
	for rows.Next() {
		job := &river.Job[GitHubPushArgs]{JobRow: &rivertype.JobRow{
			Attempt: 1, MaxAttempts: gitHubPushAttempts, State: rivertype.JobStateRunning,
		}}
		var raw []byte
		if err = rows.Scan(&job.ID, &job.CreatedAt, &raw); err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(raw, &job.Args); err != nil {
			t.Fatal(err)
		}
		queued = append(queued, job)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	return queued
}

func (f *pushFixture) queuedPushes(t *testing.T) []GitHubPushArgs {
	t.Helper()
	jobs := f.queuedJobs(t)
	args := make([]GitHubPushArgs, 0, len(jobs))
	for _, job := range jobs {
		args = append(args, job.Args)
	}
	return args
}

// run runs a queued push deploy as River does: the job row is running while it works.
func (f *pushFixture) run(t *testing.T, job *river.Job[GitHubPushArgs]) error {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), "UPDATE river_job SET state = 'running', attempt = 1 WHERE id = $1",
		job.ID); err != nil {
		t.Fatal(err)
	}
	return f.worker.Work(rivertest.WorkContext(t.Context(), f.server.jobs), job)
}

// work runs each queued push deploy once.
func (f *pushFixture) work(t *testing.T) {
	t.Helper()
	for _, job := range f.queuedJobs(t) {
		if err := f.run(t, job); err != nil {
			t.Fatalf("work push: %v", err)
		}
	}
}

func (f *pushFixture) setAutoDeploy(t *testing.T, on bool) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), "UPDATE github_sources SET auto_deploy = $2 WHERE resource_id = $1",
		f.resourceID, on); err != nil {
		t.Fatal(err)
	}
}

func (f *pushFixture) pushBuilds(t *testing.T) []genDb.Build {
	t.Helper()
	rows, err := f.pool.Query(t.Context(), "SELECT id FROM builds WHERE resource_id = $1 AND source_type = 'github'",
		f.resourceID)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		t.Fatal(err)
	}
	builds := make([]genDb.Build, 0, len(ids))
	for _, id := range ids {
		build, getErr := f.queries.GetBuildByID(t.Context(), id)
		if getErr != nil {
			t.Fatal(getErr)
		}
		builds = append(builds, build)
	}
	return builds
}

func (f *pushFixture) pushDeployments(t *testing.T) []genDb.Deployment {
	t.Helper()
	rows, err := f.pool.Query(t.Context(), "SELECT id FROM deployments WHERE resource_id = $1 AND trigger = 'push'",
		f.resourceID)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		t.Fatal(err)
	}
	deployments := make([]genDb.Deployment, 0, len(ids))
	for _, id := range ids {
		deployment, getErr := f.queries.GetDeploymentByID(t.Context(), id)
		if getErr != nil {
			t.Fatal(getErr)
		}
		deployments = append(deployments, deployment)
	}
	return deployments
}

func TestGitHubPushBuildsAndDeploysThePushedCommit(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)

	if code := f.push(t, pushPayload("refs/heads/main")); code != http.StatusAccepted {
		t.Fatalf("push answered %d, want %d", code, http.StatusAccepted)
	}
	if got := f.pushBuilds(t); len(got) != 0 {
		t.Fatalf("builds before the job ran = %d, want none", len(got))
	}
	f.work(t)

	builds := f.pushBuilds(t)
	if len(builds) != 1 {
		t.Fatalf("builds = %d, want 1", len(builds))
	}
	build := builds[0]
	got := []string{
		*build.GitCommit, *build.GitRepository, *build.GitBranch, *build.GitCommitMessage, string(build.Status),
	}
	want := []string{
		pushSHA, githubBuildRepo, githubBuildBranch, "Fix the header", string(genDb.BuildStatusAwaitingUpload),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("build commit, repository, branch, message and status = %v, want %v", got, want)
	}
	var downloads int
	if err := f.pool.QueryRow(t.Context(), "SELECT count(*) FROM river_job WHERE kind = $1 AND args->>'build_id' = $2",
		GitHubSourceArgs{}.Kind(), build.ID.String()).Scan(&downloads); err != nil || downloads != 1 {
		t.Fatalf("download jobs for the build = %d, %v; want 1", downloads, err)
	}

	deployments := f.pushDeployments(t)
	if len(deployments) != 1 {
		t.Fatalf("push deployments = %d, want 1", len(deployments))
	}
	deployment := deployments[0]
	if deployment.BuildID == nil || *deployment.BuildID != build.ID || deployment.CommitSha == nil ||
		*deployment.CommitSha != pushSHA || deployment.EnvironmentID != f.envID {
		t.Fatalf("deployment = %+v, want build %s at %s", deployment, build.ID, pushSHA)
	}
	if got := f.deploymentStatus(t, deployment.ID); got != genDb.DeploymentStatusBuilding {
		t.Fatalf("deployment status = %s, want building", got)
	}

	var principalType, principalName string
	var data []byte
	if err := f.pool.QueryRow(t.Context(), "SELECT principal_type, principal_name, data FROM audit_log WHERE id = $1",
		deployment.RequestedByAuditID).Scan(&principalType, &principalName, &data); err != nil {
		t.Fatal(err)
	}
	if principalType != string(genDb.PrincipalTypeSystem) || principalName != pushLogin ||
		!strings.Contains(string(data), `"githubLogin": "`+pushLogin+`"`) ||
		!strings.Contains(string(data), `"commit": "`+pushSHA+`"`) ||
		!strings.Contains(string(data), `"trigger": "push"`) {
		t.Fatalf("audit record = %s %q %s", principalType, principalName, data)
	}
	var eventData []byte
	if err := f.pool.QueryRow(t.Context(), "SELECT data FROM events WHERE type = $1 AND subject_id = $2",
		events.DeploymentCreated, deployment.ID).Scan(&eventData); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(eventData), `"githubLogin": "`+pushLogin+`"`) ||
		!strings.Contains(string(eventData), `"trigger": "push"`) {
		t.Fatalf("deployment.created data = %s", eventData)
	}
}

func TestGitHubPushQueuesEverySourceTrackingTheBranch(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	resource, err := f.queries.GetResourceByID(t.Context(), f.resourceID)
	if err != nil {
		t.Fatal(err)
	}
	saveOn := func(name, repository, branch string, autoDeploy bool) uuid.UUID {
		id := f.tenant.resource(t, resource.WorkspaceID, name, &resourcev1.ServiceSpec{})
		if _, upsertErr := f.queries.UpsertGitHubSource(t.Context(), genDb.UpsertGitHubSourceParams{
			ResourceID: id, EnvironmentID: f.envID, InstallationID: githubBuildInstallation,
			Repository: repository, Branch: branch, Folder: ".", AutoDeploy: &autoDeploy,
		}); upsertErr != nil {
			t.Fatal(upsertErr)
		}
		return id
	}
	api := saveOn("api", "acme/web", githubBuildBranch, true)
	saveOn("paused", githubBuildRepo, githubBuildBranch, false)
	saveOn("staging", githubBuildRepo, "staging", true)
	saveOn("other", "Acme/Other", githubBuildBranch, true)

	if code := f.push(t, pushPayload("refs/heads/main")); code != http.StatusAccepted {
		t.Fatalf("push answered %d", code)
	}
	queued := f.queuedPushes(t)
	got := map[uuid.UUID]bool{}
	for _, args := range queued {
		got[args.ResourceID] = true
		if args.Commit != pushSHA || args.Pusher != pushLogin || args.EnvironmentID != f.envID {
			t.Fatalf("queued = %+v", args)
		}
	}
	if len(queued) != 2 || !got[f.resourceID] || !got[api] {
		t.Fatalf("queued = %+v, want the service and api", queued)
	}
}

func TestGitHubPushDeploysNothingForOtherDeliveries(t *testing.T) {
	t.Parallel()
	deleted := pushPayload("refs/heads/main")
	deleted["deleted"], deleted["head_commit"], deleted["after"] = true, nil, strings.Repeat("0", 40)
	unlinked := pushPayload("refs/heads/main")
	unlinked["installation"] = map[string]any{"id": 999}
	tests := []struct {
		name    string
		event   string
		payload map[string]any
		secret  string
		want    int
	}{
		{"another branch", gitHubEventPush, pushPayload("refs/heads/feature"), pushSecret, http.StatusNoContent},
		{"a tag", gitHubEventPush, pushPayload("refs/tags/main"), pushSecret, http.StatusNoContent},
		{"a deleted branch", gitHubEventPush, deleted, pushSecret, http.StatusNoContent},
		{"another event", "ping", pushPayload("refs/heads/main"), pushSecret, http.StatusNoContent},
		{"an unlinked installation", gitHubEventPush, unlinked, pushSecret, http.StatusNoContent},
		{"a forged signature", gitHubEventPush, pushPayload("refs/heads/main"), "guess", http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newPushFixture(t)
			if code := f.deliver(t, tt.event, uuid.New(), tt.payload, tt.secret); code != tt.want {
				t.Fatalf("answered %d, want %d", code, tt.want)
			}
			if queued := f.queuedPushes(t); len(queued) != 0 {
				t.Fatalf("queued = %+v, want none", queued)
			}
			var deliveries int
			if err := f.pool.QueryRow(t.Context(), "SELECT count(*) FROM github_deliveries").
				Scan(&deliveries); err != nil ||
				deliveries != 0 {
				t.Fatalf("recorded deliveries = %d, %v", deliveries, err)
			}
		})
	}
}

func TestGitHubPushRefusesAnOversizedBody(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	body := bytes.Repeat([]byte(" "), maxWebhookBytes+1)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, GitHubWebhookPath, bytes.NewReader(body))
	req.Header.Set("X-Github-Event", gitHubEventPush)
	rec := httptest.NewRecorder()
	f.webhook.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("answered %d, want %d", rec.Code, http.StatusRequestEntityTooLarge)
	}
}

func TestGitHubPushRedeliveryQueuesOnce(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	delivery := uuid.New()
	if code := f.deliver(t, gitHubEventPush, delivery, pushPayload("refs/heads/main"), pushSecret); code !=
		http.StatusAccepted {
		t.Fatalf("first delivery answered %d", code)
	}
	if code := f.deliver(t, gitHubEventPush, delivery, pushPayload("refs/heads/main"), pushSecret); code !=
		http.StatusNoContent {
		t.Fatalf("redelivery answered %d, want %d", code, http.StatusNoContent)
	}
	f.work(t)
	if got := len(f.pushDeployments(t)); got != 1 {
		t.Fatalf("push deployments = %d, want 1", got)
	}
}

func TestGitHubPushSkipsASourceThatTurnedAutoDeployOff(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	f.setAutoDeploy(t, false)
	if code := f.push(t, pushPayload("refs/heads/main")); code != http.StatusNoContent {
		t.Fatalf("push with auto-deploy off answered %d", code)
	}

	f.setAutoDeploy(t, true)
	if code := f.push(t, pushPayload("refs/heads/main")); code != http.StatusAccepted {
		t.Fatalf("push answered %d", code)
	}
	f.setAutoDeploy(t, false)
	f.work(t)
	if builds, deployments := f.pushBuilds(t), f.pushDeployments(t); len(builds) != 0 || len(deployments) != 0 {
		t.Fatalf("after auto-deploy was turned off: %d builds, %d deployments", len(builds), len(deployments))
	}
}

func TestGitHubPushDeploysNothingWhereNothingRuns(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	if _, err := f.pool.Exec(t.Context(), "UPDATE placements SET desired_deleted = true"); err != nil {
		t.Fatal(err)
	}
	if code := f.push(t, pushPayload("refs/heads/main")); code != http.StatusAccepted {
		t.Fatalf("push answered %d", code)
	}
	f.work(t)
	if builds, deployments := f.pushBuilds(t), f.pushDeployments(t); len(builds) != 0 || len(deployments) != 0 {
		t.Fatalf("with nothing running: %d builds, %d deployments", len(builds), len(deployments))
	}
}

func TestGitHubPushDeploysAServiceThatReadsASecret(t *testing.T) {
	t.Parallel()
	running := imageService()
	running.Env = secretEnvOf([]string{databaseURLName})
	base := newGitHubBuildFixture(t)
	base.storeSecret(t, newTestKeyProvider(t, "k1"), databaseURLName, databaseURLValue)
	f := pushFixtureRunning(t, base, running, base.workspaceReadScopes(t))
	if code := f.push(t, pushPayload("refs/heads/main")); code != http.StatusAccepted {
		t.Fatalf("push answered %d", code)
	}
	f.work(t)
	deployments := f.pushDeployments(t)
	if len(deployments) != 1 {
		t.Fatalf("push deployments = %d, want 1", len(deployments))
	}
	if _, read := deployments[0].SecretEnv[databaseURLName]; !read {
		t.Fatalf("secret env = %v, want %s", deployments[0].SecretEnv, databaseURLName)
	}
}

func TestGitHubPushCompletesItsJobWithTheDeploy(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	if code := f.push(t, pushPayload("refs/heads/main")); code != http.StatusAccepted {
		t.Fatalf("push answered %d", code)
	}
	jobs := f.queuedJobs(t)
	if len(jobs) != 1 {
		t.Fatalf("queued = %d, want 1", len(jobs))
	}
	if err := f.run(t, jobs[0]); err != nil {
		t.Fatalf("work push: %v", err)
	}
	// No River client runs here, so only the deploy's own transaction can have completed the job.
	var state string
	if err := f.pool.QueryRow(t.Context(), "SELECT state FROM river_job WHERE id = $1", jobs[0].ID).
		Scan(&state); err != nil || state != string(rivertype.JobStateCompleted) {
		t.Fatalf("job state after the deploy = %q, %v; want completed", state, err)
	}
	if got := len(f.pushDeployments(t)); got != 1 {
		t.Fatalf("push deployments = %d, want 1", got)
	}
}

const olderPushSHA = "4444444444444444444444444444444444444444"

// pushTwice delivers a push of olderPushSHA, then one of pushSHA, and returns their queued jobs.
func (f *pushFixture) pushTwice(t *testing.T) (older, newer *river.Job[GitHubPushArgs]) {
	t.Helper()
	first := pushPayload("refs/heads/main")
	first["after"] = olderPushSHA
	for _, payload := range []map[string]any{first, pushPayload("refs/heads/main")} {
		if code := f.push(t, payload); code != http.StatusAccepted {
			t.Fatalf("push of %v answered %d", payload["after"], code)
		}
	}
	jobs := f.queuedJobs(t)
	if len(jobs) != 2 {
		t.Fatalf("queued = %d, want 2", len(jobs))
	}
	return jobs[0], jobs[1]
}

// deployedPushes returns the commits of the push deployments, oldest first.
func (f *pushFixture) deployedPushes(t *testing.T) []string {
	t.Helper()
	deployments := f.pushDeployments(t)
	slices.SortFunc(deployments, func(a, b genDb.Deployment) int { return a.CreatedAt.Compare(b.CreatedAt) })
	commits := make([]string, 0, len(deployments))
	for _, deployment := range deployments {
		commits = append(commits, *deployment.CommitSha)
	}
	return commits
}

func TestGitHubPushesEndOnTheNewestCommit(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		newerFirst bool
		want       []string
	}{
		"oldest job first": {newerFirst: false, want: []string{olderPushSHA, pushSHA}},
		"newest job first": {newerFirst: true, want: []string{pushSHA}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPushFixture(t)
			first, second := f.pushTwice(t)
			if tc.newerFirst {
				first, second = second, first
			}
			for _, job := range []*river.Job[GitHubPushArgs]{first, second} {
				if err := f.run(t, job); err != nil {
					t.Fatalf("work push %s: %v", job.Args.Commit, err)
				}
			}
			if got := f.deployedPushes(t); !slices.Equal(got, tc.want) {
				t.Fatalf("deployed pushes = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestGitHubPushStaysSkippedAfterTheNewerBuildFailed(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	older, newer := f.pushTwice(t)
	if err := f.run(t, newer); err != nil {
		t.Fatalf("work newer push: %v", err)
	}
	if _, err := f.pool.Exec(t.Context(), "UPDATE builds SET status = 'failed', finished_at = NOW()"); err != nil {
		t.Fatal(err)
	}
	if err := f.run(t, older); err != nil {
		t.Fatalf("work older push: %v", err)
	}
	if got := f.deployedPushes(t); !slices.Equal(got, []string{pushSHA}) {
		t.Fatalf("deployed pushes = %v, want only %s", got, pushSHA)
	}
}

func TestGitHubPushDeploysDespiteAnUnfinishedUpload(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	if code := f.push(t, pushPayload("refs/heads/main")); code != http.StatusAccepted {
		t.Fatalf("push answered %d", code)
	}
	f.create(t, 10)
	f.work(t)
	if got := f.deployedPushes(t); !slices.Equal(got, []string{pushSHA}) {
		t.Fatalf("deployed pushes = %v, want %s", got, pushSHA)
	}
}

func TestGitHubPushYieldsToAVersionDeployedAfterIt(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		digest string
		want   []string
	}{
		"another image":  {digest: "sha256:" + strings.Repeat("e", 64), want: []string{}},
		"the same image": {digest: testDigest, want: []string{pushSHA}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPushFixture(t)
			if code := f.push(t, pushPayload("refs/heads/main")); code != http.StatusAccepted {
				t.Fatalf("push answered %d", code)
			}
			resolver := &fakeResolver{digest: tc.digest, entrypoint: testEntrypoint, cmd: testCmd}
			if _, err := deployResolving(t, f.deployFixture, resolver, &deploymentv1.CreateDeploymentRequest{
				ResourceId: f.resourceID.String(), Regions: []string{testRegion}, EnvironmentId: f.envID.String(),
				Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: imageService()}},
			}); err != nil {
				t.Fatalf("deploy after the push: %v", err)
			}
			f.work(t)
			if got := f.deployedPushes(t); !slices.Equal(got, tc.want) {
				t.Fatalf("deployed pushes = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestGitHubPushRefusedShowsAsAFailedBuild(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	if _, err := f.pool.Exec(t.Context(), "UPDATE clusters SET is_active = false"); err != nil {
		t.Fatal(err)
	}
	if code := f.push(t, pushPayload("refs/heads/main")); code != http.StatusAccepted {
		t.Fatalf("push answered %d", code)
	}
	f.work(t)
	builds := f.pushBuilds(t)
	if len(builds) != 1 || builds[0].Status != genDb.BuildStatusFailed || builds[0].Message == "" ||
		*builds[0].GitCommit != pushSHA {
		t.Fatalf("builds = %+v, want one failed build of %s with the refusal", builds, pushSHA)
	}
	var reason string
	if err := f.pool.QueryRow(t.Context(), "SELECT reason FROM events WHERE type = $1 AND subject_id = $2",
		events.BuildFailed, builds[0].ID).Scan(&reason); err != nil || reason != events.BuildFailurePushRefused {
		t.Fatalf("build.failed reason = %q, %v; want %s", reason, err, events.BuildFailurePushRefused)
	}
	if got := len(f.pushDeployments(t)); got != 0 {
		t.Fatalf("push deployments = %d, want 0", got)
	}
	var state string
	if err := f.pool.QueryRow(t.Context(), "SELECT state FROM river_job WHERE kind = $1", GitHubPushArgs{}.Kind()).
		Scan(&state); err != nil || state != string(rivertype.JobStateCompleted) {
		t.Fatalf("job state = %q, %v; want completed", state, err)
	}
}

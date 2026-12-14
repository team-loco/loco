package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/githubapp"
	"github.com/team-loco/loco/api/reqctx"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	githubv1 "github.com/team-loco/loco/gen/go/loco/github/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	"github.com/team-loco/loco/internal/githubtest"
	"github.com/team-loco/loco/internal/rpc"
)

const (
	repoFileWorker = `  worker:
    repo: acme/web
    context: app
    port: 8080
    regions:
      us-ca-1: { cpu: 100m, memory: 64Mi, replicas: { min: 1, max: 1 } }
`
	nextBranch  = "next"
	movedCommit = "5555555555555555555555555555555555555555"
	acmeLogin   = "Acme"
	shipIt      = "Ship it"
)

// repoPlanFixture plans and applies files against an organization whose installation reads Acme/Web.
type repoPlanFixture struct {
	*deployFixture
	server *PlanServer
	github *githubtest.Server
}

func newRepoPlanFixture(t *testing.T) *repoPlanFixture {
	t.Helper()
	f := newDeployFixture(t)
	f.prepareApply(t)
	f.markClustersHealthy(t)
	fake := githubtest.New(t)
	fake.AddInstallation(acmeInstallation, "Acme", &githubtest.Repo{
		FullName: acmeRepo, DefaultBranch: defaultBranch,
		Branches: map[string]githubtest.Commit{
			defaultBranch: {SHA: acmeCommit, Message: shipIt},
			nextBranch:    {SHA: acmeCommit, Message: shipIt},
		},
	})
	if _, err := f.queries.LinkGitHubInstallation(t.Context(), genDb.LinkGitHubInstallationParams{
		ID: acmeInstallation, OrgID: f.tenant.orgID, AccountLogin: acmeLogin,
	}); err != nil {
		t.Fatalf("link installation: %v", err)
	}
	return &repoPlanFixture{
		deployFixture: f,
		server:        repoPlanServer(t, f, githubapp.New(fakeConfig(fake), http.DefaultClient)),
		github:        fake,
	}
}

// repoPlanServer plans with app and builds repositories; without app it neither resolves nor builds them.
func repoPlanServer(t *testing.T, f *deployFixture, app *githubapp.App) *PlanServer {
	t.Helper()
	var jobs *river.Client[pgx.Tx]
	if app != nil {
		var err error
		if jobs, err = river.NewClient(riverpgxv5.New(f.pool), &river.Config{}); err != nil {
			t.Fatal(err)
		}
	}
	builds := BuildConfig{
		TargetPlatform: testPlatform, ClusterSilentAfter: testClusterSilentAfter,
		RegistryHost: testRegistryHost, RegistryPrefix: "builds",
	}
	return NewPlanServer(
		f.pool, f.queries, &fakeResolver{digest: testDigest}, testRegistryHost, testServiceDefaults(),
		testSecretConfig(), testClusterSilentAfter, limits.Defaults(), mustPurgeQueue(f.pool), app, builds, jobs,
		BucketConfig{},
	)
}

func (f *repoPlanFixture) plan(t *testing.T, file string) (*planv1.PlanResponse, error) {
	t.Helper()
	ctx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{Scopes: f.workspaceReadScopes(t)})
	return f.server.Plan(ctx, &planv1.PlanRequest{File: []byte(file), EnvironmentId: f.envID.String()})
}

func (f *repoPlanFixture) apply(t *testing.T, file string, req *planv1.ApplyRequest) *planv1.ApplyResponse {
	t.Helper()
	resp, err := f.tryApply(t, file, req)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	return resp
}

// tryApply plans the file and applies the plan with req.
func (f *repoPlanFixture) tryApply(
	t *testing.T, file string, req *planv1.ApplyRequest,
) (*planv1.ApplyResponse, error) {
	t.Helper()
	planned, err := f.plan(t, file)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if req == nil {
		req = &planv1.ApplyRequest{}
	}
	req.File = []byte(file)
	req.EnvironmentId = f.envID.String()
	req.Revision = planned.GetRevision()
	req.Images = planned.GetImages()
	req.ConfirmDestructive = true
	req.ConfirmImport = true
	ctx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{
		UserID: f.userID, ActorType: genDb.DeploymentActorTypeUser,
		Method: genDb.DeploymentMethodWeb, Scopes: f.adminScopes(t),
	})
	return f.server.Apply(ctx, req)
}

// source returns the worker's saved source in the environment, or false without one.
func (f *repoPlanFixture) source(t *testing.T) (genDb.GithubSource, bool) {
	t.Helper()
	res, found := f.resourceByName(t, applyWorker)
	if !found {
		t.Fatalf("%s does not exist", applyWorker)
	}
	source, err := f.queries.GetGitHubSource(t.Context(), genDb.GetGitHubSourceParams{
		ResourceID: res.ID, EnvironmentID: f.envID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return genDb.GithubSource{}, false
	}
	if err != nil {
		t.Fatalf("get source: %v", err)
	}
	return source, true
}

func onlyPlanOperation(t *testing.T, planned *planv1.PlanResponse) *planv1.PlanOperation {
	t.Helper()
	if len(planned.GetErrors()) > 0 || len(planned.GetOperations()) != 1 {
		t.Fatalf("plan = %v, want one operation and no errors", planned)
	}
	return planned.GetOperations()[0]
}

func hasChange(op *planv1.PlanOperation, path, before, after string) bool {
	return slices.ContainsFunc(op.GetChanges(), func(change *planv1.FieldChange) bool {
		return change.GetPath() == path && change.GetBefore() == before && change.GetAfter() == after
	})
}

func TestApplySavesChangesAndRemovesARepoServiceSource(t *testing.T) {
	t.Parallel()
	f := newRepoPlanFixture(t)
	file := planFileHeader + repoFileWorker

	planned, err := f.plan(t, file)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	created := onlyPlanOperation(t, planned)
	if created.GetKind() != planv1.PlanOperationKind_PLAN_OPERATION_KIND_CREATE ||
		!hasChange(created, "repo", "", acmeRepo) || !hasChange(created, "branch", "", defaultBranch) {
		t.Fatalf("operation = %v, want a create from %s %s", created, acmeRepo, defaultBranch)
	}
	f.apply(t, file, nil)
	source, saved := f.source(t)
	if !saved || source.Repository != acmeRepo || source.Branch != defaultBranch || source.Folder != sourceFolder ||
		source.InstallationID != acmeInstallation || source.DockerfilePath != nil {
		t.Fatalf("source = %+v (saved %v), want %s %s in %s", source, saved, acmeRepo, defaultBranch, sourceFolder)
	}

	unchanged, err := f.plan(t, file)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if op := onlyPlanOperation(
		t,
		unchanged,
	); slices.ContainsFunc(
		op.GetChanges(),
		func(change *planv1.FieldChange) bool {
			return change.GetPath() != "enabled"
		},
	) {
		t.Fatalf("operation = %v, want only the start the build allows", op)
	}

	nextFile := strings.Replace(file, "    repo: acme/web\n", "    repo: acme/web\n    branch: next\n", 1)
	planned, err = f.plan(t, nextFile)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if changed := onlyPlanOperation(t, planned); !hasChange(changed, "branch", defaultBranch, nextBranch) {
		t.Fatalf("operation = %v, want the branch changed to %s", changed, nextBranch)
	}
	f.apply(t, nextFile, nil)
	if source, _ = f.source(t); source.Branch != nextBranch {
		t.Fatalf("branch = %s, want %s", source.Branch, nextBranch)
	}

	uploadFile := strings.Replace(file, "    repo: acme/web\n", "", 1)
	planned, err = f.plan(t, uploadFile)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if removed := onlyPlanOperation(t, planned); !hasChange(removed, "repo", acmeRepo, "") ||
		!hasChange(removed, "branch", nextBranch, "") {
		t.Fatalf("operation = %v, want the repository removed", removed)
	}
	f.apply(t, uploadFile, nil)
	if _, saved = f.source(t); saved {
		t.Fatal("the source is still saved after the file dropped repo")
	}
}

func TestApplyRemovesADashboardSourceFromAFileManagedService(t *testing.T) {
	t.Parallel()
	f := newRepoPlanFixture(t)
	file := planFileHeader + strings.Replace(repoFileWorker, "    repo: acme/web\n", "", 1)
	f.apply(t, file, nil)
	res, _ := f.resourceByName(t, applyWorker)
	if _, err := f.queries.UpsertGitHubSource(t.Context(), genDb.UpsertGitHubSourceParams{
		ResourceID: res.ID, EnvironmentID: f.envID, InstallationID: acmeInstallation,
		Repository: acmeRepo, Branch: defaultBranch, Folder: sourceFolder,
	}); err != nil {
		t.Fatalf("save source: %v", err)
	}

	planned, err := f.plan(t, file)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if op := onlyPlanOperation(t, planned); !hasChange(op, "repo", acmeRepo, "") {
		t.Fatalf("operation = %v, want the saved repository removed", op)
	}
	f.apply(t, file, nil)
	if _, saved := f.source(t); saved {
		t.Fatal("the dashboard source survived the apply")
	}
}

func TestApplyBuildsARepositoryServiceAndDeploysTheBuild(t *testing.T) {
	t.Parallel()
	f := newRepoPlanFixture(t)
	file := planFileHeader + repoFileWorker

	created := f.apply(t, file, &planv1.ApplyRequest{RepositoryBuilds: []string{applyWorker}})
	first := f.requireRepositoryBuild(t, created)
	if source, saved := f.source(t); !saved || source.Repository != acmeRepo || source.Folder != sourceFolder {
		t.Fatalf("source = %+v (saved %v), want %s in %s", source, saved, acmeRepo, sourceFolder)
	}

	portFile := strings.Replace(file, "    port: 8080\n", "    port: 9090\n", 1)
	updated := f.apply(t, portFile, &planv1.ApplyRequest{RepositoryBuilds: []string{applyWorker}})
	if second := f.requireRepositoryBuild(t, updated); second == first {
		t.Fatalf("the second apply deployed the first build %s again", first)
	}
	planned, err := f.plan(t, portFile)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if op := onlyPlanOperation(t, planned); len(op.GetChanges()) != 0 || !op.GetNeedsDeploy() {
		t.Fatalf("operation = %v, want only the build the download has yet to finish", op)
	}
}

// requireRepositoryBuild checks the apply started one build of the branch's commit, queued its
// download, and deployed the worker from it once, and returns the build's ID.
func (f *repoPlanFixture) requireRepositoryBuild(t *testing.T, resp *planv1.ApplyResponse) string {
	t.Helper()
	builds := resp.GetBuilds()
	if len(builds) != 1 || builds[0].GetService() != applyWorker || builds[0].GetRepository() != acmeRepo ||
		builds[0].GetBranch() != defaultBranch || builds[0].GetCommit() != acmeCommit ||
		builds[0].GetFolder() != sourceFolder {
		t.Fatalf("builds = %v, want one of %s %s at %s in %s",
			builds, acmeRepo, defaultBranch, acmeCommit, sourceFolder)
	}
	buildID := builds[0].GetBuildId()
	build, err := f.queries.GetBuildByID(t.Context(), uuid.MustParse(buildID))
	if err != nil {
		t.Fatalf("get build: %v", err)
	}
	if build.Status != genDb.BuildStatusAwaitingUpload || build.SourceType != buildSourceTypeGitHub ||
		build.GitCommit == nil || *build.GitCommit != acmeCommit || *build.OriginEnvironmentID != f.envID {
		t.Fatalf("build = %+v, want a GitHub build of %s awaiting its download", build, acmeCommit)
	}
	var queued int
	if err = f.pool.QueryRow(t.Context(), "SELECT count(*) FROM river_job WHERE kind = $1 AND args->>'build_id' = $2",
		GitHubSourceArgs{}.Kind(), buildID).Scan(&queued); err != nil || queued != 1 {
		t.Fatalf("queued downloads = %d (%v), want 1", queued, err)
	}
	deployments := resp.GetDeployments()
	if len(deployments) != 1 || f.deployedBuild(t, deployments[0]) != buildID {
		t.Fatalf("deployments = %v, want one from build %s", deployments, buildID)
	}
	return buildID
}

func TestApplyRefusesARepositoryBuildItCannotStart(t *testing.T) {
	t.Parallel()
	f := newRepoPlanFixture(t)
	file := planFileHeader + repoFileWorker
	uploadFile := planFileHeader + strings.Replace(repoFileWorker, "    repo: acme/web\n", "", 1)

	_, err := f.tryApply(t, uploadFile, &planv1.ApplyRequest{RepositoryBuilds: []string{applyWorker}})
	requireCode(t, err, connect.CodeInvalidArgument, "a repository build of an uploaded service")
	_, err = f.tryApply(t, file, &planv1.ApplyRequest{
		RepositoryBuilds: []string{applyWorker}, Provision: []string{applyWorker},
	})
	requireCode(t, err, connect.CodeInvalidArgument, "a repository build with provision")

	app := githubapp.New(fakeConfig(f.github), http.DefaultClient)
	unbuilt := &repoPlanFixture{deployFixture: f.deployFixture, server: repoPlanServer(t, f.deployFixture, app)}
	unbuilt.server.jobs = nil
	_, err = unbuilt.tryApply(t, file, &planv1.ApplyRequest{RepositoryBuilds: []string{applyWorker}})
	wantBuildsUnavailable(t, err, ErrBuildsNotEnabled.Error())
	if f.hasResource(t, applyWorker) {
		t.Fatal("a refused apply created the service")
	}
}

func TestApplyRefusedForAMovedRevisionStartsNoRepositoryBuild(t *testing.T) {
	t.Parallel()
	f := newRepoPlanFixture(t)
	file := planFileHeader + repoFileWorker
	f.apply(t, file, &planv1.ApplyRequest{RepositoryBuilds: []string{applyWorker}})
	planned, err := f.plan(t, file)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	f.apply(t, file, &planv1.ApplyRequest{RepositoryBuilds: []string{applyWorker}})

	ctx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{
		UserID: f.userID, ActorType: genDb.DeploymentActorTypeUser,
		Method: genDb.DeploymentMethodWeb, Scopes: f.adminScopes(t),
	})
	_, err = f.server.Apply(ctx, &planv1.ApplyRequest{
		File: []byte(file), EnvironmentId: f.envID.String(), Revision: planned.GetRevision(),
		Images: planned.GetImages(), RepositoryBuilds: []string{applyWorker},
	})
	requireCode(t, err, connect.CodeFailedPrecondition, "an apply of a moved revision")
	var builds int
	if err = f.pool.QueryRow(t.Context(), "SELECT count(*) FROM builds").Scan(&builds); err != nil || builds != 2 {
		t.Fatalf("builds = %d (%v), want the two of the applies that went through", builds, err)
	}
}

func TestPlanNeedsAnInstallationThatReadsTheRepository(t *testing.T) {
	t.Parallel()
	f := newRepoPlanFixture(t)
	file := planFileHeader + strings.Replace(repoFileWorker, "acme/web", "other/web", 1)

	_, err := f.plan(t, file)
	requireCode(t, err, connect.CodeFailedPrecondition, "the plan")
	if _, ok := rpc.ErrorDetail[*githubv1.InstallationRequired](err); !ok {
		t.Fatalf("err = %v, want an InstallationRequired detail", err)
	}
	if f.hasResource(t, applyWorker) {
		t.Fatal("the plan created the service")
	}

	_, err = repoPlanServer(t, f.deployFixture, nil).Plan(
		reqctx.WithPrincipal(context.Background(), reqctx.Principal{Scopes: f.workspaceReadScopes(t)}),
		&planv1.PlanRequest{File: []byte(planFileHeader + repoFileWorker), EnvironmentId: f.envID.String()},
	)
	if _, ok := rpc.ErrorDetail[*githubv1.GitHubUnavailable](err); !ok {
		t.Fatalf("err = %v, want a GitHubUnavailable detail on a server without the app", err)
	}
}

func TestPlanReportsAMissingBranchAtTheService(t *testing.T) {
	t.Parallel()
	f := newRepoPlanFixture(t)
	file := planFileHeader + strings.Replace(
		repoFileWorker,
		"    repo: acme/web\n",
		"    repo: acme/web\n    branch: gone\n",
		1,
	)

	planned, err := f.plan(t, file)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	errs := planned.GetErrors()
	if len(errs) != 1 || errs[0].GetService() != applyWorker || errs[0].GetPath() != "repo" ||
		!strings.Contains(errs[0].GetMessage(), "branch gone") {
		t.Fatalf("errors = %v, want the missing branch at %s.repo", errs, applyWorker)
	}
}

func TestApplyRecordsTheCommitOfAGitHubBuild(t *testing.T) {
	t.Parallel()
	f := newRepoPlanFixture(t)
	file := planFileHeader + repoFileWorker
	f.apply(t, file, nil)
	buildID := f.addSucceededBuild(t, applyWorker, railpackBuild, sourceFolder)
	if _, err := f.pool.Exec(t.Context(), `UPDATE builds SET source_type = 'github', git_commit = $2 WHERE id = $1`,
		buildID, acmeCommit); err != nil {
		t.Fatalf("mark build as GitHub's: %v", err)
	}

	resp := f.apply(t, file, &planv1.ApplyRequest{
		Builds: map[string]string{applyWorker: buildID.String()},
		Commit: &deploymentv1.SourceCommit{Sha: "2222222222222222222222222222222222222222"},
	})
	if len(resp.GetDeployments()) != 1 {
		t.Fatalf("deployments = %v, want one", resp.GetDeployments())
	}
	deployment, err := f.queries.GetDeploymentByID(
		t.Context(),
		uuid.MustParse(resp.GetDeployments()[0].GetDeploymentId()),
	)
	if err != nil {
		t.Fatalf("get deployment: %v", err)
	}
	if deployment.CommitSha == nil || *deployment.CommitSha != acmeCommit {
		t.Fatalf("commit = %v, want the build's %s", deployment.CommitSha, acmeCommit)
	}
}

func TestPlanNeedsABuildAfterAnApplySavedANewSource(t *testing.T) {
	t.Parallel()
	f := newRepoPlanFixture(t)
	file := planFileHeader + repoFileWorker
	f.apply(t, file, nil)
	buildID := f.addSucceededBuild(t, applyWorker, railpackBuild, sourceFolder)
	if _, err := f.pool.Exec(t.Context(), `UPDATE builds SET source_type = 'github', git_repository = $2,
		git_branch = $3, git_commit = $4 WHERE id = $1`, buildID, acmeRepo, defaultBranch, acmeCommit); err != nil {
		t.Fatalf("mark build as the repository's: %v", err)
	}
	f.apply(t, file, &planv1.ApplyRequest{Builds: map[string]string{applyWorker: buildID.String()}})
	if planned, err := f.plan(t, file); err != nil || len(planned.GetOperations()) != 0 {
		t.Fatalf("plan after the build = %v, %v; want nothing", planned, err)
	}

	nextFile := strings.Replace(file, "    repo: acme/web\n", "    repo: acme/web\n    branch: next\n", 1)
	f.apply(t, nextFile, nil)
	planned, err := f.plan(t, nextFile)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if op := onlyPlanOperation(t, planned); !op.GetNeedsDeploy() || len(op.GetChanges()) != 0 {
		t.Fatalf("operation = %v, want the build the saved branch still needs", op)
	}
}

func TestPlanChecksTheDefaultBranch(t *testing.T) {
	t.Parallel()
	f := newRepoPlanFixture(t)
	f.github.AddInstallation(
		otherInstallation,
		"Empty",
		&githubtest.Repo{FullName: "Empty/web", DefaultBranch: defaultBranch},
	)
	if _, err := f.queries.LinkGitHubInstallation(t.Context(), genDb.LinkGitHubInstallationParams{
		ID: otherInstallation, OrgID: f.tenant.orgID, AccountLogin: "Empty",
	}); err != nil {
		t.Fatalf("link installation: %v", err)
	}

	planned, err := f.plan(t, planFileHeader+strings.Replace(repoFileWorker, "acme/web", "empty/web", 1))
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if errs := planned.GetErrors(); len(errs) != 1 || !strings.Contains(errs[0].GetMessage(), "branch main") {
		t.Fatalf("errors = %v, want the empty default branch", errs)
	}
}

func TestApplyKeepsTheSourceOfAServiceThatRunsAnImage(t *testing.T) {
	t.Parallel()
	f := newRepoPlanFixture(t)
	f.apply(t, planFileHeader+repoFileWorker, nil)
	imageFile := planFileHeader + strings.Replace(repoFileWorker, "    repo: acme/web\n    context: app\n",
		"    image: nginx:1.27\n", 1)

	planned, err := f.plan(t, imageFile)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if op := onlyPlanOperation(t, planned); hasChange(op, "repo", acmeRepo, "") {
		t.Fatalf("operation = %v, want the saved repository left alone", op)
	}
	f.apply(t, imageFile, nil)
	if source, saved := f.source(t); !saved || source.Repository != acmeRepo {
		t.Fatalf("source = %+v (saved %v), want %s kept", source, saved, acmeRepo)
	}
	if settled, err := f.plan(t, imageFile); err != nil || len(settled.GetOperations()) != 0 {
		t.Fatalf("plan of the deployed image = %v, %v; want nothing", settled, err)
	}
}

func TestQuickDeployKeepsTheSavedSourceWithoutCallingGitHub(t *testing.T) {
	t.Parallel()
	f := newRepoPlanFixture(t)
	f.apply(t, planFileHeader+repoFileWorker, nil)
	offline := &repoPlanFixture{deployFixture: f.deployFixture, server: repoPlanServer(t, f.deployFixture, nil)}
	uploadFile := planFileHeader + strings.Replace(repoFileWorker, "    repo: acme/web\n    context: app\n", "", 1)

	ctx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{Scopes: f.workspaceReadScopes(t)})
	planned, err := offline.server.Plan(ctx, &planv1.PlanRequest{
		File: []byte(uploadFile), EnvironmentId: f.envID.String(), KeepSavedSources: true,
	})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if op := onlyPlanOperation(
		t,
		planned,
	); hasChange(op, "repo", acmeRepo, "") ||
		hasChange(op, "context", sourceFolder, ".") {
		t.Fatalf("operation = %v, want the saved source left out", op)
	}
	offline.apply(t, uploadFile, &planv1.ApplyRequest{KeepSavedSources: true})
	if source, saved := f.source(t); !saved || source.Repository != acmeRepo || source.Folder != sourceFolder {
		t.Fatalf("source = %+v (saved %v), want %s in %s kept", source, saved, acmeRepo, sourceFolder)
	}
}

func TestApplyTurnsAutoDeployOffWithoutRedeploying(t *testing.T) {
	t.Parallel()
	f := newRepoPlanFixture(t)
	file := planFileHeader + repoFileWorker
	f.apply(t, file, nil)
	buildID := f.addSucceededBuild(t, applyWorker, railpackBuild, sourceFolder)
	if _, err := f.pool.Exec(t.Context(), `UPDATE builds SET source_type = 'github', git_repository = $2,
		git_branch = $3, git_commit = $4 WHERE id = $1`, buildID, acmeRepo, defaultBranch, acmeCommit); err != nil {
		t.Fatalf("mark build as the repository's: %v", err)
	}
	f.apply(t, file, &planv1.ApplyRequest{Builds: map[string]string{applyWorker: buildID.String()}})
	if source, _ := f.source(t); !source.AutoDeploy {
		t.Fatal("a source the file saved without autoDeploy has auto-deploy off, want on")
	}
	deployments := f.deploymentCount(t, applyWorker)

	offFile := strings.Replace(file, "    repo: acme/web\n", "    repo: acme/web\n    autoDeploy: false\n", 1)
	planned, err := f.plan(t, offFile)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	op := onlyPlanOperation(t, planned)
	if len(op.GetChanges()) != 1 || !hasChange(op, "autoDeploy", "true", "false") || op.GetNeedsDeploy() {
		t.Fatalf("operation = %v, want only auto-deploy turned off, without a build", op)
	}
	f.apply(t, offFile, nil)
	if source, _ := f.source(t); source.AutoDeploy {
		t.Fatal("auto-deploy is still on after the file turned it off")
	}
	if got := f.deploymentCount(t, applyWorker); got != deployments {
		t.Fatalf("deployments = %d after turning auto-deploy off, want %d", got, deployments)
	}
	if again, err := f.plan(t, offFile); err != nil || len(again.GetOperations()) != 0 {
		t.Fatalf("plan after the apply = %v, %v; want nothing", again, err)
	}

	productionOff := file + "    environments:\n      " + statusProduction + ":\n        autoDeploy: false\n"
	if again, err := f.plan(t, productionOff); err != nil || len(again.GetOperations())+len(again.GetErrors()) != 0 {
		t.Fatalf("plan with the same setting as an override = %v, %v; want nothing", again, err)
	}
}

// movingBranch answers every second branch lookup with movedCommit, as if a push landed between
// the two lookups of one plan.
type movingBranch struct {
	mu      sync.Mutex
	lookups int
}

func (m *movingBranch) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil || !strings.Contains(req.URL.Path, "/branches/") {
		return resp, err
	}
	m.mu.Lock()
	m.lookups++
	moved := m.lookups%2 == 0
	m.mu.Unlock()
	if !moved {
		return resp, nil
	}
	body, err := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); err != nil || closeErr != nil {
		return nil, errors.Join(err, closeErr)
	}
	body = bytes.ReplaceAll(body, []byte(acmeCommit), []byte(movedCommit))
	resp.Body, resp.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	return resp, nil
}

func TestApplyBuildsOneCommitForTwoSpellingsOfABranch(t *testing.T) {
	t.Parallel()
	f := newRepoPlanFixture(t)
	app := githubapp.New(fakeConfig(f.github), &http.Client{Transport: &movingBranch{}})
	f.server = repoPlanServer(t, f.deployFixture, app)
	named := strings.NewReplacer(
		"  worker:", "  named:", "    repo: acme/web\n", "    repo: Acme/Web\n    branch: main\n",
	).Replace(repoFileWorker)
	file := planFileHeader + repoFileWorker + named

	resp := f.apply(t, file, &planv1.ApplyRequest{RepositoryBuilds: []string{"named", applyWorker}})
	builds := resp.GetBuilds()
	if len(builds) != 2 || builds[0].GetCommit() != builds[1].GetCommit() {
		t.Fatalf("builds = %v, want both services built from one commit of %s", builds, defaultBranch)
	}
}

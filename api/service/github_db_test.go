package service

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/githubapp"
	"github.com/team-loco/loco/api/pkg/githubapp/githubapptest"
	githubv1 "github.com/team-loco/loco/gen/go/loco/github/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/rpc"
)

const (
	acmeInstallation  = 101
	otherInstallation = 202
	acmeCommit        = "1111111111111111111111111111111111111111"
	acmeRepo          = "Acme/Web"
	sourceFolder      = "app"
	defaultBranch     = "main"
)

type gitHubFixture struct {
	tenant
	pool        *pgxpool.Pool
	queries     *genDb.Queries
	github      *githubapptest.Server
	server      *GitHubServer
	workspaceID uuid.UUID
	envID       uuid.UUID
	resourceID  uuid.UUID
}

func newGitHubFixture(t *testing.T) *gitHubFixture {
	t.Helper()
	pool := dbtest.NewPool(t)
	queries := genDb.New(pool)
	tn := seedTenant(t, pool, queries, "owner@example.com", "acme")
	workspaceID := tn.workspace(t, "ws")
	fake := githubapptest.New(t)
	fake.AddInstallation(acmeInstallation, "Acme", &githubapptest.Repo{
		FullName: acmeRepo, DefaultBranch: defaultBranch,
		Branches: map[string]githubapptest.Commit{defaultBranch: {SHA: acmeCommit, Message: "Ship it"}},
	})
	fake.AddInstallation(otherInstallation, "Other")
	return &gitHubFixture{
		tenant:      tn,
		pool:        pool,
		queries:     queries,
		github:      fake,
		server:      NewGitHubServer(pool, queries, githubapp.New(fake.Config(), http.DefaultClient)),
		workspaceID: workspaceID,
		envID:       tn.defaultEnvironment(t, workspaceID),
		resourceID:  tn.resource(t, workspaceID, "web", &resourcev1.ServiceSpec{}),
	}
}

// connect starts and completes a connection of the Acme installation to org.
func (f *gitHubFixture) connect(t *testing.T, ctx context.Context, orgID uuid.UUID) error {
	t.Helper()
	state := f.start(t, ctx, orgID)
	code := "code-" + uuid.NewString()
	f.github.AddCode(code, acmeInstallation)
	_, err := f.server.CompleteInstallation(ctx, &githubv1.CompleteInstallationRequest{
		State: state, InstallationId: acmeInstallation, Code: code,
	})
	return err
}

func (f *gitHubFixture) start(t *testing.T, ctx context.Context, orgID uuid.UUID) string {
	t.Helper()
	started, err := f.server.StartInstallation(ctx, &githubv1.StartInstallationRequest{OrgId: orgID.String()})
	if err != nil {
		t.Fatalf("start installation: %v", err)
	}
	installURL, err := url.Parse(started.GetInstallUrl())
	if err != nil {
		t.Fatal(err)
	}
	return installURL.Query().Get("state")
}

func (f *gitHubFixture) installations(t *testing.T, ctx context.Context, orgID uuid.UUID) []*githubv1.Installation {
	t.Helper()
	listed, err := f.server.ListInstallations(ctx, &githubv1.ListInstallationsRequest{OrgId: orgID.String()})
	if err != nil {
		t.Fatalf("list installations: %v", err)
	}
	return listed.GetInstallations()
}

func TestGitHubConnectLinksTheInstallationOnce(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	ctx := f.owner(t)
	state := f.start(t, ctx, f.orgID)
	f.github.AddCode(personMember, acmeInstallation)

	completed, err := f.server.CompleteInstallation(ctx, &githubv1.CompleteInstallationRequest{
		State: state, InstallationId: acmeInstallation, Code: personMember,
	})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if completed.GetOrgId() != f.orgID.String() || completed.GetInstallation().GetAccountLogin() != "Acme" {
		t.Fatalf("completed = %v", completed)
	}
	if listed := f.installations(t, f.owner(t), f.orgID); len(listed) != 1 || listed[0].GetId() != acmeInstallation {
		t.Fatalf("installations = %v", listed)
	}

	_, err = f.server.CompleteInstallation(ctx, &githubv1.CompleteInstallationRequest{
		State: state, InstallationId: acmeInstallation, Code: personMember,
	})
	requireCode(t, err, connect.CodeFailedPrecondition, "the call")
}

func TestGitHubConnectRefusesAnExpiredState(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	ctx := f.owner(t)
	state := f.start(t, ctx, f.orgID)
	expire(t, f.pool, gitHubInstallKey(state))
	f.github.AddCode(personMember, acmeInstallation)

	_, err := f.server.CompleteInstallation(ctx, &githubv1.CompleteInstallationRequest{
		State: state, InstallationId: acmeInstallation, Code: personMember,
	})
	requireCode(t, err, connect.CodeFailedPrecondition, "the call")
	if listed := f.installations(t, f.owner(t), f.orgID); len(listed) != 0 {
		t.Fatalf("installations = %v, want none", listed)
	}
}

func TestGitHubConnectNeedsTheUserWhoStartedIt(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	state := f.start(t, f.owner(t), f.orgID)
	f.github.AddCode(personMember, acmeInstallation)
	other := signUp(t, openResolver(t, f.pool), "other@example.com", "other@example.com")
	for _, scope := range []genDb.Scope{genDb.ScopeMember, genDb.ScopeWrite} {
		if err := f.queries.AddUserScope(t.Context(), genDb.AddUserScopeParams{
			UserID: other, EntityType: genDb.EntityTypeOrganization, EntityID: f.orgID, Scope: scope,
		}); err != nil {
			t.Fatal(err)
		}
	}

	_, err := f.server.CompleteInstallation(scoped(t, f.queries, other), &githubv1.CompleteInstallationRequest{
		State: state, InstallationId: acmeInstallation, Code: personMember,
	})
	requireCode(t, err, connect.CodePermissionDenied, "the call")
	if listed := f.installations(t, f.owner(t), f.orgID); len(listed) != 0 {
		t.Fatalf("installations = %v, want none", listed)
	}
}

func TestGitHubConnectNeedsTheGitHubUsersAccess(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	ctx := f.owner(t)
	state := f.start(t, ctx, f.orgID)
	f.github.AddCode("outsider", otherInstallation)

	_, err := f.server.CompleteInstallation(ctx, &githubv1.CompleteInstallationRequest{
		State: state, InstallationId: acmeInstallation, Code: "outsider",
	})
	requireCode(t, err, connect.CodePermissionDenied, "the call")
	if listed := f.installations(t, f.owner(t), f.orgID); len(listed) != 0 {
		t.Fatalf("installations = %v, want none", listed)
	}
}

func TestGitHubConnectRefusesAnInstallationAnotherOrgOwns(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	if err := f.connect(t, f.owner(t), f.orgID); err != nil {
		t.Fatalf("first connect: %v", err)
	}
	rival := seedTenant(t, f.pool, f.queries, "rival@example.com", "rival")

	err := f.connect(t, rival.owner(t), rival.orgID)
	requireCode(t, err, connect.CodeAlreadyExists, "the call")
	if listed := f.installations(t, rival.owner(t), rival.orgID); len(listed) != 0 {
		t.Fatalf("rival installations = %v, want none", listed)
	}
}

func TestGitHubResolveRepositoryUsesOnlyTheOrgsInstallations(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	resolve := func(ctx context.Context, workspaceID uuid.UUID, repository string) (*githubv1.Repository, error) {
		resp, err := f.server.ResolveRepository(ctx, &githubv1.ResolveRepositoryRequest{
			WorkspaceId: workspaceID.String(), Repository: repository,
		})
		return resp.GetRepository(), err
	}

	_, err := resolve(f.owner(t), f.workspaceID, "acme/web")
	requireInstallationRequired(t, err)

	if err = f.connect(t, f.owner(t), f.orgID); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{"acme/web", "https://github.com/ACME/web.git"} {
		repo, resolveErr := resolve(f.owner(t), f.workspaceID, input)
		if resolveErr != nil {
			t.Fatalf("resolve %s: %v", input, resolveErr)
		}
		if repo.GetFullName() != acmeRepo || repo.GetInstallationId() != acmeInstallation {
			t.Fatalf("resolve %s = %v", input, repo)
		}
	}
	_, err = resolve(f.owner(t), f.workspaceID, "acme/private")
	requireInstallationRequired(t, err)

	rival := seedTenant(t, f.pool, f.queries, "rival@example.com", "rival")
	_, err = resolve(rival.owner(t), rival.workspace(t, "ws"), "acme/web")
	requireInstallationRequired(t, err)
}

func requireInstallationRequired(t *testing.T, err error) {
	t.Helper()
	requireCode(t, err, connect.CodeFailedPrecondition, "the call")
	if _, ok := rpc.ErrorDetail[*githubv1.InstallationRequired](err); !ok {
		t.Fatalf("err = %v, want an InstallationRequired detail", err)
	}
}

func TestGitHubListsRepositoriesAndBranches(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	if err := f.connect(t, f.owner(t), f.orgID); err != nil {
		t.Fatal(err)
	}
	repos, err := f.server.ListRepositories(f.owner(t), &githubv1.ListRepositoriesRequest{
		WorkspaceId: f.workspaceID.String(), InstallationId: acmeInstallation,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(repos.GetRepositories()) != 1 || repos.GetRepositories()[0].GetFullName() != acmeRepo ||
		repos.GetNextPageToken() != "" {
		t.Fatalf("repositories = %v", repos)
	}
	_, err = f.server.ListRepositories(f.owner(t), &githubv1.ListRepositoriesRequest{
		WorkspaceId: f.workspaceID.String(), InstallationId: otherInstallation,
	})
	requireCode(t, err, connect.CodeNotFound, "the call")

	branches, err := f.server.ListBranches(f.owner(t), &githubv1.ListBranchesRequest{
		WorkspaceId: f.workspaceID.String(), Repository: "acme/web",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := branches.GetBranches(); len(got) != 1 || got[0] != defaultBranch {
		t.Fatalf("branches = %v", got)
	}
}

func (f *gitHubFixture) getSource(t *testing.T) *githubv1.GetSourceResponse {
	t.Helper()
	got, err := f.server.GetSource(f.owner(t), &githubv1.GetSourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
	})
	if err != nil {
		t.Fatalf("get source: %v", err)
	}
	return got
}

func (f *gitHubFixture) setSource(t *testing.T, revision int64, branch string) (*githubv1.SetSourceResponse, error) {
	t.Helper()
	return f.server.SetSource(f.owner(t), &githubv1.SetSourceRequest{
		ResourceId:     f.resourceID.String(),
		EnvironmentId:  f.envID.String(),
		Revision:       revision,
		Repository:     "github.com/acme/web",
		Branch:         branch,
		Folder:         sourceFolder,
		DockerfilePath: new("deploy/Dockerfile"),
	})
}

func TestGitHubSourceSetGetDeleteWithTheRevisionGuard(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	if err := f.connect(t, f.owner(t), f.orgID); err != nil {
		t.Fatal(err)
	}
	initial := f.getSource(t)
	if initial.GetSource() != nil {
		t.Fatalf("source before set = %v", initial.GetSource())
	}

	_, err := f.setSource(t, initial.GetRevision(), "gone")
	requireCode(t, err, connect.CodeNotFound, "the call")

	set, err := f.setSource(t, initial.GetRevision(), defaultBranch)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	want := &githubv1.Source{
		Repository:     acmeRepo,
		Branch:         defaultBranch,
		Folder:         sourceFolder,
		DockerfilePath: new("deploy/Dockerfile"),
	}
	got := f.getSource(t)
	if got.GetRevision() != set.GetRevision() || got.GetRevision() <= initial.GetRevision() ||
		got.GetSource().String() != want.String() {
		t.Fatalf("after set: %v, want source %v at revision %d", got, want, set.GetRevision())
	}

	_, err = f.setSource(t, initial.GetRevision(), defaultBranch)
	requireCode(t, err, connect.CodeFailedPrecondition, "the call")
	_, err = f.server.DeleteSource(f.owner(t), &githubv1.DeleteSourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Revision: initial.GetRevision(),
	})
	requireCode(t, err, connect.CodeFailedPrecondition, "the call")

	deleted, err := f.server.DeleteSource(f.owner(t), &githubv1.DeleteSourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Revision: set.GetRevision(),
	})
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if after := f.getSource(t); after.GetSource() != nil || after.GetRevision() != deleted.GetRevision() {
		t.Fatalf("after delete: %v, want no source at revision %d", after, deleted.GetRevision())
	}
}

func TestGitHubUnavailableWithoutAnApp(t *testing.T) {
	t.Parallel()
	pool := dbtest.NewPool(t)
	queries := genDb.New(pool)
	tn := seedTenant(t, pool, queries, "owner@example.com", "acme")
	server := NewGitHubServer(pool, queries, nil)

	_, err := server.StartInstallation(tn.owner(t), &githubv1.StartInstallationRequest{OrgId: tn.orgID.String()})
	requireCode(t, err, connect.CodeFailedPrecondition, "the call")
	if _, ok := rpc.ErrorDetail[*githubv1.GitHubUnavailable](err); !ok {
		t.Fatalf("err = %v, want a GitHubUnavailable detail", err)
	}
}

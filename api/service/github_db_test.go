package service

import (
	"context"
	"maps"
	"net/http"
	"net/url"
	"path"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/githubapp"
	githubv1 "github.com/team-loco/loco/gen/go/loco/github/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/githubtest"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/rpc"
)

const (
	accountAvailable = githubv1.InstalledAccountStatus_INSTALLED_ACCOUNT_STATUS_AVAILABLE
	accountConnected = githubv1.InstalledAccountStatus_INSTALLED_ACCOUNT_STATUS_CONNECTED
	accountNotAdmin  = githubv1.InstalledAccountStatus_INSTALLED_ACCOUNT_STATUS_NOT_ADMIN
	accountUnknown   = githubv1.InstalledAccountStatus_INSTALLED_ACCOUNT_STATUS_ROLE_UNKNOWN

	acmeInstallation  = 101
	otherInstallation = 202
	acmeCommit        = "1111111111111111111111111111111111111111"
	acmeRepo          = "Acme/Web"
	acmeAdminCode     = "acme-admin"
	acmeShortName     = "acme/web"
	sourceFolder      = "app"
	defaultBranch     = "main"
)

type gitHubFixture struct {
	tenant
	pool        *pgxpool.Pool
	queries     *genDb.Queries
	github      *githubtest.Server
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
	fake := githubtest.New(t)
	fake.AddInstallation(acmeInstallation, "Acme", &githubtest.Repo{
		FullName: acmeRepo, DefaultBranch: defaultBranch,
		Branches: map[string]githubtest.Commit{defaultBranch: {SHA: acmeCommit, Message: "Ship it"}},
	})
	fake.AddInstallation(otherInstallation, "Other")
	fake.AddCode(acmeAdminCode, "carol")
	fake.SetRole("acme", "carol", "admin")
	return &gitHubFixture{
		tenant:      tn,
		pool:        pool,
		queries:     queries,
		github:      fake,
		server:      NewGitHubServer(pool, queries, githubapp.New(fakeConfig(fake), http.DefaultClient)),
		workspaceID: workspaceID,
		envID:       tn.defaultEnvironment(t, workspaceID),
		resourceID:  tn.resource(t, workspaceID, "web", &resourcev1.ServiceSpec{}),
	}
}

// connect starts and completes a connection of installation id to org as an admin of its account.
func (f *gitHubFixture) connect(t *testing.T, ctx context.Context, orgID uuid.UUID, id int64) error {
	t.Helper()
	state := f.start(t, ctx, orgID)
	f.authorize(t, ctx, state, acmeAdminCode)
	return f.complete(ctx, state, id)
}

func (f *gitHubFixture) complete(ctx context.Context, state string, id int64) error {
	_, err := f.server.CompleteInstallation(ctx, &githubv1.CompleteInstallationRequest{
		State: state, InstallationId: id,
	})
	return err
}

func (f *gitHubFixture) tryAuthorize(
	ctx context.Context, state, code string,
) (*githubv1.AuthorizeInstallationResponse, error) {
	return f.server.AuthorizeInstallation(ctx, &githubv1.AuthorizeInstallationRequest{State: state, Code: code})
}

func (f *gitHubFixture) authorize(
	t *testing.T, ctx context.Context, state, code string,
) *githubv1.AuthorizeInstallationResponse {
	t.Helper()
	authorized, err := f.tryAuthorize(ctx, state, code)
	if err != nil {
		t.Fatalf("authorize installation: %v", err)
	}
	return authorized
}

// statuses maps each listed account to its status.
func statuses(authorized *githubv1.AuthorizeInstallationResponse) map[string]githubv1.InstalledAccountStatus {
	out := map[string]githubv1.InstalledAccountStatus{}
	for _, account := range authorized.GetAccounts() {
		out[account.GetLogin()] = account.GetStatus()
	}
	return out
}

func (f *gitHubFixture) start(t *testing.T, ctx context.Context, orgID uuid.UUID) string {
	t.Helper()
	started, err := f.server.StartInstallation(ctx, &githubv1.StartInstallationRequest{OrgId: orgID.String()})
	if err != nil {
		t.Fatalf("start installation: %v", err)
	}
	authorizeURL, err := url.Parse(started.GetAuthorizeUrl())
	if err != nil {
		t.Fatal(err)
	}
	return authorizeURL.Query().Get("state")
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

	authorized := f.authorize(t, ctx, state, acmeAdminCode)
	want := map[string]githubv1.InstalledAccountStatus{acmeLogin: accountAvailable}
	if got := statuses(authorized); authorized.GetOrgId() != f.orgID.String() || !maps.Equal(got, want) {
		t.Fatalf("authorized = %v", authorized)
	}
	completed, err := f.server.CompleteInstallation(ctx, &githubv1.CompleteInstallationRequest{
		State: state, InstallationId: acmeInstallation,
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
	requireCode(t, f.complete(ctx, state, acmeInstallation), connect.CodeFailedPrecondition, "reused state")
	_, err = f.tryAuthorize(ctx, state, acmeAdminCode)
	requireCode(t, err, connect.CodeFailedPrecondition, "authorizing a completed connection")
}

func TestGitHubConnectMarksAccountsThatCannotBeConnected(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	f.github.SetRole("other", "carol", "member")
	const refused = 303
	f.github.AddInstallation(refused, "Guarded")
	f.github.SetRole("guarded", "carol", githubtest.RoleRefused)
	if err := f.connect(t, f.owner(t), f.orgID, acmeInstallation); err != nil {
		t.Fatal(err)
	}

	state := f.start(t, f.owner(t), f.orgID)
	got := statuses(f.authorize(t, f.owner(t), state, acmeAdminCode))
	want := map[string]githubv1.InstalledAccountStatus{
		acmeLogin: accountConnected, "Other": accountNotAdmin, "Guarded": accountUnknown,
	}
	if !maps.Equal(got, want) {
		t.Fatalf("accounts = %v, want %v", got, want)
	}
	requireCode(t, f.complete(f.owner(t), state, refused), connect.CodePermissionDenied, "a refused role lookup")
}

func TestGitHubConnectRefusesAnExpiredState(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	ctx := f.owner(t)
	state := f.start(t, ctx, f.orgID)
	expire(t, f.pool, gitHubInstallKey(f.ownerID))
	_, err := f.tryAuthorize(ctx, state, acmeAdminCode)
	requireCode(t, err, connect.CodeFailedPrecondition, "authorizing an expired state")

	state = f.start(t, ctx, f.orgID)
	f.authorize(t, ctx, state, acmeAdminCode)
	expire(t, f.pool, gitHubInstallKey(f.ownerID))
	requireCode(t, f.complete(ctx, state, acmeInstallation),
		connect.CodeFailedPrecondition, "completing an expired state")

	if listed := f.installations(t, f.owner(t), f.orgID); len(listed) != 0 {
		t.Fatalf("installations = %v, want none", listed)
	}
	listed, err := f.server.ListInstallations(ctx, &githubv1.ListInstallationsRequest{OrgId: f.orgID.String()})
	if err != nil || !listed.GetConfigured() {
		t.Fatalf("list with an app = %v, %v; want configured true", listed, err)
	}
}

func TestGitHubConnectKeepsTheStateThroughFailedAttempts(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	state := f.start(t, f.owner(t), f.orgID)
	other := signUp(t, openResolver(t, f.pool), "other@example.com", "other@example.com")
	for _, scope := range []genDb.Scope{genDb.ScopeMember, genDb.ScopeWrite} {
		if err := f.queries.AddUserScope(t.Context(), genDb.AddUserScopeParams{
			UserID: other, EntityType: genDb.EntityTypeOrganization, EntityID: f.orgID, Scope: scope,
		}); err != nil {
			t.Fatal(err)
		}
	}
	stranger := scoped(t, f.queries, other)

	_, err := f.tryAuthorize(stranger, state, acmeAdminCode)
	requireCode(t, err, connect.CodeFailedPrecondition, "another user authorizing")
	_, err = f.tryAuthorize(f.owner(t), state, "expired-code")
	requireCode(t, err, connect.CodeFailedPrecondition, "a code GitHub refuses")
	_, err = f.tryAuthorize(f.owner(t), "other-state", acmeAdminCode)
	requireCode(t, err, connect.CodeFailedPrecondition, "authorizing with a wrong state")

	f.authorize(t, f.owner(t), state, acmeAdminCode)
	requireCode(t, f.complete(stranger, state, acmeInstallation),
		connect.CodeFailedPrecondition, "another user completing")
	requireCode(t, f.complete(f.owner(t), "other-state", acmeInstallation),
		connect.CodeFailedPrecondition, "completing with a wrong state")
	if err = f.complete(f.owner(t), state, acmeInstallation); err != nil {
		t.Fatalf("complete after failed attempts: %v", err)
	}
}

func TestGitHubConnectNeedsAnAdminOfTheAccount(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	f.github.AddCode("member", "dave")
	f.github.SetRole("acme", "dave", "member")
	ctx := f.owner(t)
	state := f.start(t, ctx, f.orgID)

	requireCode(t, f.complete(ctx, state, acmeInstallation), connect.CodePermissionDenied, "before authorizing")
	f.authorize(t, ctx, state, "member")
	requireCode(t, f.complete(ctx, state, acmeInstallation), connect.CodePermissionDenied, "organization member")
	f.authorize(t, ctx, state, acmeAdminCode)
	requireCode(t, f.complete(ctx, state, otherInstallation), connect.CodePermissionDenied, "an account not listed")
	if listed := f.installations(t, f.owner(t), f.orgID); len(listed) != 0 {
		t.Fatalf("installations = %v, want none", listed)
	}
}

// A code works once on GitHub, so the second call answers from what the server stored.
func TestGitHubConnectRepeatsTheListForTheSameCode(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	ctx := f.owner(t)
	state := f.start(t, ctx, f.orgID)
	first := f.authorize(t, ctx, state, acmeAdminCode)
	f.github.RemoveCode(acmeAdminCode)

	if again := f.authorize(t, ctx, state, acmeAdminCode); !maps.Equal(statuses(again), statuses(first)) {
		t.Fatalf("accounts = %v, want %v", statuses(again), statuses(first))
	}
	if err := f.complete(ctx, state, acmeInstallation); err != nil {
		t.Fatalf("complete: %v", err)
	}
}

func TestGitHubConnectListsAnAccountInstalledAfterAuthorizing(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	ctx := f.owner(t)
	state := f.start(t, ctx, f.orgID)
	f.authorize(t, ctx, state, acmeAdminCode)

	const installed = 303
	f.github.AddUserInstallation(installed, "carol")
	requireCode(
		t,
		f.complete(ctx, state, installed),
		connect.CodePermissionDenied,
		"an install GitHub has not confirmed",
	)
	f.github.AddCode("after-install", "carol")
	f.authorize(t, ctx, state, "after-install")
	if err := f.complete(ctx, state, installed); err != nil {
		t.Fatalf("complete after installing: %v", err)
	}
}

func TestGitHubConnectNeedsThePermissionAtEveryStep(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	state := f.start(t, f.owner(t), f.orgID)
	f.authorize(t, f.owner(t), state, acmeAdminCode)
	if _, err := f.pool.Exec(t.Context(), "DELETE FROM user_scopes WHERE user_id = $1", f.ownerID); err != nil {
		t.Fatal(err)
	}
	demoted := scoped(t, f.queries, f.ownerID)

	_, err := f.tryAuthorize(demoted, state, acmeAdminCode)
	requireCode(t, err, connect.CodePermissionDenied, "authorizing")
	requireCode(t, f.complete(demoted, state, acmeInstallation), connect.CodePermissionDenied, "completing")
}

func TestGitHubConnectASecondStartEndsTheFirst(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	ctx := f.owner(t)
	first := f.start(t, ctx, f.orgID)
	f.authorize(t, ctx, first, acmeAdminCode)
	second := f.start(t, ctx, f.orgID)

	requireCode(t, f.complete(ctx, first, acmeInstallation), connect.CodeFailedPrecondition, "the first tab")
	requireCode(
		t,
		f.complete(ctx, second, acmeInstallation),
		connect.CodePermissionDenied,
		"the second before authorizing",
	)
	f.authorize(t, ctx, second, acmeAdminCode)
	if err := f.complete(ctx, second, acmeInstallation); err != nil {
		t.Fatalf("complete the second: %v", err)
	}
}

// hookedReplace runs before ahead of each Replace.
type hookedReplace struct {
	authStore

	before func()
}

func (s hookedReplace) Replace(ctx context.Context, key string, previous, value []byte, ttl time.Duration) error {
	s.before()
	return s.authStore.Replace(ctx, key, previous, value, ttl)
}

func TestGitHubConnectAStartAfterGitHubAnsweredWins(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	ctx := f.owner(t)
	first := f.start(t, ctx, f.orgID)
	var second string
	store := f.server.state
	f.server.state = hookedReplace{authStore: store, before: func() { second = f.start(t, ctx, f.orgID) }}
	_, err := f.tryAuthorize(ctx, first, acmeAdminCode)
	requireCode(t, err, connect.CodeFailedPrecondition, "the replaced connection")
	f.server.state = store

	f.authorize(t, ctx, second, acmeAdminCode)
	if err = f.complete(ctx, second, acmeInstallation); err != nil {
		t.Fatalf("complete the second: %v", err)
	}
}

func TestGitHubConnectExpiresWhileGitHubAnswers(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	ctx := f.owner(t)
	state := f.start(t, ctx, f.orgID)
	key := gitHubInstallKey(f.ownerID)
	f.server.state = hookedReplace{authStore: f.server.state, before: func() { expire(t, f.pool, key) }}
	_, err := f.tryAuthorize(ctx, state, acmeAdminCode)
	requireCode(t, err, connect.CodeFailedPrecondition, "a connection that expired meanwhile")
}

func TestGitHubConnectTakesOnlyTheConnectionItRead(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	ctx := f.owner(t)
	state := f.start(t, ctx, f.orgID)
	_, err := f.server.take(ctx, gitHubInstallKey(f.ownerID), []byte("an earlier connection"))
	requireCode(t, err, connect.CodeFailedPrecondition, "taking a connection that changed")
	f.authorize(t, ctx, state, acmeAdminCode)
}

func TestGitHubConnectStoresNoUserToken(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	ctx := f.owner(t)
	state := f.start(t, ctx, f.orgID)
	f.authorize(t, ctx, state, acmeAdminCode)
	stored, err := f.queries.GetAuthState(ctx, gitHubInstallKey(f.ownerID))
	if err != nil {
		t.Fatal(err)
	}
	// The fake's token ends in the code it was issued for.
	if strings.Contains(string(stored), acmeAdminCode) || strings.Contains(string(stored), state) {
		t.Fatalf("stored connection holds a secret: %s", stored)
	}
}

func TestGitHubReinstallReplacesTheOlderInstallation(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	if err := f.connect(t, f.owner(t), f.orgID, acmeInstallation); err != nil {
		t.Fatal(err)
	}
	if _, err := f.setSource(t, f.getSource(t).GetRevision(), defaultBranch); err != nil {
		t.Fatal(err)
	}
	const reinstalled = 303
	f.github.Remove(acmeInstallation)
	f.github.AddInstallation(reinstalled, "acme", &githubtest.Repo{
		FullName: acmeRepo, DefaultBranch: defaultBranch,
		Branches: map[string]githubtest.Commit{defaultBranch: {SHA: acmeCommit}},
	})

	if err := f.connect(t, f.owner(t), f.orgID, reinstalled); err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	if listed := f.installations(t, f.owner(t), f.orgID); len(listed) != 1 || listed[0].GetId() != reinstalled {
		t.Fatalf("installations = %v, want only %d", listed, reinstalled)
	}
	resolved, err := f.server.ResolveRepository(f.owner(t), &githubv1.ResolveRepositoryRequest{
		WorkspaceId: f.workspaceID.String(), Repository: acmeShortName,
	})
	if err != nil || resolved.GetRepository().GetInstallationId() != reinstalled {
		t.Fatalf("resolve after reinstall = %v, %v", resolved, err)
	}
	if source := f.getSource(t).GetSource(); source.GetRepository() != acmeRepo {
		t.Fatalf("source after reinstall = %v", source)
	}
}

func TestGitHubConnectRefusesAnInstallationAnotherOrgOwns(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	if err := f.connect(t, f.owner(t), f.orgID, acmeInstallation); err != nil {
		t.Fatalf("first connect: %v", err)
	}
	rival := seedTenant(t, f.pool, f.queries, "rival@example.com", "rival")

	err := f.connect(t, rival.owner(t), rival.orgID, acmeInstallation)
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

	_, err := resolve(f.owner(t), f.workspaceID, acmeShortName)
	requireInstallationRequired(t, err)

	if err = f.connect(t, f.owner(t), f.orgID, acmeInstallation); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{acmeShortName, "https://github.com/ACME/web.git"} {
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
	_, err = resolve(rival.owner(t), rival.workspace(t, "ws"), acmeShortName)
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
	if err := f.connect(t, f.owner(t), f.orgID, acmeInstallation); err != nil {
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
		WorkspaceId: f.workspaceID.String(), Repository: acmeShortName,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := branches.GetBranches(); len(got) != 1 || got[0] != defaultBranch {
		t.Fatalf("branches = %v", got)
	}
}

func TestGitHubExposedPortReadsTheDockerfileTheSourceBuilds(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	if err := f.connect(t, f.owner(t), f.orgID, acmeInstallation); err != nil {
		t.Fatal(err)
	}
	const (
		exposing      = "FROM scratch\nEXPOSE "
		otherBranch   = "dev"
		emptyFolder   = "idle"
		sourcesFolder = "railpack"
		largeFolder   = "large"
	)
	dockerfile := func(folder string) string { return path.Join(folder, locofile.DefaultDockerfile) }
	f.github.UpdateRepo(acmeRepo, func(repo *githubtest.Repo) {
		repo.Files = map[string]map[string]string{
			defaultBranch: {
				dockerfile("."):                    exposing + "8080\n",
				dockerfile(sourceFolder):           exposing + "3000\n",
				dockerfile(sourceFolder + "/prod"): exposing + "9000\n",
				dockerfile(emptyFolder):            "FROM scratch",
				dockerfile(largeFolder):            strings.Repeat("#", githubtest.MaxFileContentBytes+1),
				sourcesFolder + "/index.js":        "",
			},
			otherBranch: {dockerfile("."): exposing + "8081\n"},
		}
	})
	for name, tt := range map[string]struct {
		branch, folder string
		dockerfile     *string
		want           int32
	}{
		"root":             {branch: defaultBranch, folder: ".", want: 8080},
		"empty folder":     {branch: defaultBranch, want: 8080},
		"folder":           {branch: defaultBranch, folder: sourceFolder, want: 3000},
		"path in a folder": {branch: defaultBranch, folder: sourceFolder, dockerfile: new(dockerfile("prod")), want: 9000},
		"other branch":     {branch: otherBranch, want: 8081},
		"nothing exposed":  {branch: defaultBranch, folder: emptyFolder},
		"no Dockerfile":    {branch: defaultBranch, folder: sourcesFolder},
		"no such branch":   {branch: "gone"},
	} {
		got, err := f.server.GetExposedPort(f.owner(t), &githubv1.GetExposedPortRequest{
			WorkspaceId: f.workspaceID.String(), Repository: acmeShortName,
			Branch: tt.branch, Folder: tt.folder, DockerfilePath: tt.dockerfile,
		})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got.GetPort() != tt.want {
			t.Errorf("%s: port = %d, want %d", name, got.GetPort(), tt.want)
		}
	}

	for name, req := range map[string]*githubv1.GetExposedPortRequest{
		"a directory":  {Folder: sourceFolder, DockerfilePath: new("prod")},
		"a large file": {Folder: largeFolder},
	} {
		req.WorkspaceId, req.Repository, req.Branch = f.workspaceID.String(), acmeShortName, defaultBranch
		_, err := f.server.GetExposedPort(f.owner(t), req)
		requireCode(t, err, connect.CodeFailedPrecondition, name)
	}
	_, err := f.server.GetExposedPort(f.owner(t), &githubv1.GetExposedPortRequest{
		WorkspaceId: f.workspaceID.String(), Repository: "elsewhere/web", Branch: defaultBranch,
	})
	requireInstallationRequired(t, err)
	_, err = f.server.GetExposedPort(t.Context(), &githubv1.GetExposedPortRequest{
		WorkspaceId: f.workspaceID.String(), Repository: acmeShortName, Branch: defaultBranch,
	})
	requireCode(t, err, connect.CodeUnauthenticated, "a call without a principal")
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
	if err := f.connect(t, f.owner(t), f.orgID, acmeInstallation); err != nil {
		t.Fatal(err)
	}
	initial := f.getSource(t)
	if initial.GetSource() != nil {
		t.Fatalf("source before set = %v", initial.GetSource())
	}
	audits := func() int {
		var n int
		if err := f.pool.QueryRow(t.Context(), "SELECT count(*) FROM audit_log WHERE resource_id = $1",
			f.resourceID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := audits()
	nothing, err := f.server.DeleteSource(f.owner(t), &githubv1.DeleteSourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Revision: initial.GetRevision(),
	})
	if err != nil || nothing.GetRevision() != initial.GetRevision() || audits() != before {
		t.Fatalf("delete without a source: %v, %v; audit rows %d -> %d", nothing, err, before, audits())
	}

	_, err = f.setSource(t, initial.GetRevision(), "gone")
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
		AutoDeploy:     true,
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

func TestGitHubSourceKeepsAutoDeployUnlessSet(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	if err := f.connect(t, f.owner(t), f.orgID, acmeInstallation); err != nil {
		t.Fatal(err)
	}
	set := func(revision int64, autoDeploy *bool) *githubv1.SetSourceResponse {
		t.Helper()
		got, err := f.server.SetSource(f.owner(t), &githubv1.SetSourceRequest{
			ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Revision: revision,
			Repository: acmeRepo, Branch: defaultBranch, AutoDeploy: autoDeploy,
		})
		if err != nil {
			t.Fatalf("set source: %v", err)
		}
		return got
	}
	created := set(f.getSource(t).GetRevision(), nil)
	if !created.GetSource().GetAutoDeploy() {
		t.Fatal("a new source has auto-deploy off, want on")
	}
	off := set(created.GetRevision(), new(false))
	if off.GetSource().GetAutoDeploy() || f.getSource(t).GetSource().GetAutoDeploy() {
		t.Fatal("auto-deploy still on after setting it off")
	}
	if kept := set(off.GetRevision(), nil); kept.GetSource().GetAutoDeploy() {
		t.Fatal("a set without auto_deploy turned it back on")
	}
}

func TestGitHubSourceRefusesAFileManagedResource(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	if err := f.connect(t, f.owner(t), f.orgID, acmeInstallation); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(
		t.Context(),
		`UPDATE resources SET partial = 'web' WHERE id = $1`,
		f.resourceID,
	); err != nil {
		t.Fatalf("give the resource to a partial: %v", err)
	}
	revision := f.getSource(t).GetRevision()

	_, err := f.setSource(t, revision, defaultBranch)
	requireCode(t, err, connect.CodeFailedPrecondition, "set")
	_, err = f.server.DeleteSource(f.owner(t), &githubv1.DeleteSourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Revision: revision,
	})
	requireCode(t, err, connect.CodeFailedPrecondition, "delete")
	if !strings.Contains(err.Error(), "loco.yaml") {
		t.Fatalf("err = %v, want it to name loco.yaml", err)
	}
	if got := f.getSource(t); got.GetSource() != nil {
		t.Fatalf("source = %v, want none", got.GetSource())
	}
}

func TestGitHubUnavailableWithoutAnApp(t *testing.T) {
	t.Parallel()
	pool := dbtest.NewPool(t)
	queries := genDb.New(pool)
	tn := seedTenant(t, pool, queries, "owner@example.com", "acme")
	server := NewGitHubServer(pool, queries, nil)
	listed, err := server.ListInstallations(tn.owner(t), &githubv1.ListInstallationsRequest{OrgId: tn.orgID.String()})
	if err != nil || listed.GetConfigured() {
		t.Fatalf("list without an app = %v, %v; want configured false", listed, err)
	}

	_, err = server.StartInstallation(tn.owner(t), &githubv1.StartInstallationRequest{OrgId: tn.orgID.String()})
	requireCode(t, err, connect.CodeFailedPrecondition, "the call")
	if _, ok := rpc.ErrorDetail[*githubv1.GitHubUnavailable](err); !ok {
		t.Fatalf("err = %v, want a GitHubUnavailable detail", err)
	}
}

// fakeConfig points the app at the fake host.
func fakeConfig(s *githubtest.Server) githubapp.Config {
	return githubapp.Config{
		AppID: githubtest.AppID, AppSlug: githubtest.AppSlug, PrivateKey: s.Key,
		ClientID: githubtest.ClientID, ClientSecret: githubtest.ClientSecret, APIURL: s.URL, WebURL: s.URL,
	}
}

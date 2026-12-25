package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	githubv1 "github.com/team-loco/loco/gen/go/loco/github/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/githubtest"
)

// sharedOrg is a second organization connected to the installation of a fixture's organization,
// with a service in its workspace that builds Acme/Web's main branch.
type sharedOrg struct {
	tenant
	workspaceID uuid.UUID
	envID       uuid.UUID
	resourceID  uuid.UUID
}

// connectSecondOrg seeds a second organization connected to the installation.
func connectSecondOrg(t *testing.T, first tenant, installationID int64) tenant {
	t.Helper()
	tn := seedTenant(t, first.pool, first.queries, "rival@example.com", "rival")
	if _, err := tn.queries.LinkGitHubInstallation(t.Context(), genDb.LinkGitHubInstallationParams{
		ID: installationID, OrgID: tn.orgID, AccountLogin: acmeLogin,
	}); err != nil {
		t.Fatalf("connect the second organization: %v", err)
	}
	return tn
}

func newSharedOrg(t *testing.T, first tenant, installationID int64) sharedOrg {
	t.Helper()
	tn := connectSecondOrg(t, first, installationID)
	workspaceID := tn.workspace(t, "ws")
	org := sharedOrg{
		tenant: tn, workspaceID: workspaceID, envID: tn.defaultEnvironment(t, workspaceID),
		resourceID: tn.resource(t, workspaceID, "web", &resourcev1.ServiceSpec{}),
	}
	saveMainSource(t, tn.queries, org.resourceID, org.envID, installationID)
	return org
}

func saveMainSource(t *testing.T, queries *genDb.Queries, resourceID, envID uuid.UUID, installationID int64) {
	t.Helper()
	if _, err := queries.UpsertGitHubSource(t.Context(), genDb.UpsertGitHubSourceParams{
		ResourceID: resourceID, EnvironmentID: envID, InstallationID: installationID,
		Repository: acmeRepo, Branch: defaultBranch, Folder: ".",
	}); err != nil {
		t.Fatalf("save source: %v", err)
	}
}

// savedSource returns the source of the resource in the environment, or false without one.
func savedSource(t *testing.T, queries *genDb.Queries, resourceID, envID uuid.UUID) (genDb.GithubSource, bool) {
	t.Helper()
	sources, err := queries.ListEnvironmentGitHubSources(t.Context(), genDb.ListEnvironmentGitHubSourcesParams{
		ResourceIds: []uuid.UUID{resourceID}, EnvironmentID: envID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) == 0 {
		return genDb.GithubSource{}, false
	}
	return sources[0], true
}

func disconnect(t *testing.T, tn tenant, installationID int64) {
	t.Helper()
	if _, err := NewGitHubServer(tn.pool, tn.queries, nil).DisconnectInstallation(
		tn.owner(t), &githubv1.DisconnectInstallationRequest{
			OrgId: tn.orgID.String(), InstallationId: installationID,
		},
	); err != nil {
		t.Fatalf("disconnect: %v", err)
	}
}

func TestGitHubAccountConnectsToSeveralOrganizations(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	if err := f.connect(t, f.owner(t), f.orgID, acmeInstallation); err != nil {
		t.Fatalf("first connect: %v", err)
	}
	if _, err := f.setSource(t, f.getSource(t).GetRevision(), defaultBranch); err != nil {
		t.Fatal(err)
	}
	second := seedTenant(t, f.pool, f.queries, "rival@example.com", "rival")
	workspaceID := second.workspace(t, "ws")
	listRepositories := func() error {
		_, err := f.server.ListRepositories(second.owner(t), &githubv1.ListRepositoriesRequest{
			WorkspaceId: workspaceID.String(), InstallationId: acmeInstallation,
		})
		return err
	}
	requireCode(t, listRepositories(), connect.CodeNotFound, "repositories of another organization's connection")

	if err := f.connect(t, second.owner(t), second.orgID, acmeInstallation); err != nil {
		t.Fatalf("second connect: %v", err)
	}
	if err := listRepositories(); err != nil {
		t.Fatalf("repositories through the second connection: %v", err)
	}
	for _, tn := range []tenant{f.tenant, second} {
		listed := f.installations(t, tn.owner(t), tn.orgID)
		if len(listed) != 1 || listed[0].GetId() != acmeInstallation {
			t.Fatalf("installations of %s = %v", tn.orgID, listed)
		}
	}
	if source := f.getSource(t).GetSource(); source.GetRepository() != acmeRepo {
		t.Fatalf("the first organization's source after the second connected = %v", source)
	}
}

func TestGitHubAccountReconnectsAfterADisconnect(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	if err := f.connect(t, f.owner(t), f.orgID, acmeInstallation); err != nil {
		t.Fatal(err)
	}
	second := seedTenant(t, f.pool, f.queries, "rival@example.com", "rival")
	wantStatus := func(when string, want githubv1.InstalledAccountStatus) (state string) {
		t.Helper()
		state = f.start(t, second.owner(t), second.orgID)
		if got := statuses(f.authorize(t, second.owner(t), state, acmeAdminCode))[acmeLogin]; got != want {
			t.Fatalf("%s the account is %s, want %s", when, got, want)
		}
		return state
	}

	for _, when := range []string{"before connecting", "after disconnecting"} {
		state := wantStatus(when, accountAvailable)
		if err := f.complete(second.owner(t), state, acmeInstallation); err != nil {
			t.Fatalf("connect %s: %v", when, err)
		}
		wantStatus("once connected", accountConnected)
		disconnect(t, second, acmeInstallation)
	}
	if listed := f.installations(t, f.owner(t), f.orgID); len(listed) != 1 {
		t.Fatalf("the first organization's installations = %v, want its connection kept", listed)
	}
}

func TestGitHubReinstallMovesOnlyTheReconnectingOrganization(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	if err := f.connect(t, f.owner(t), f.orgID, acmeInstallation); err != nil {
		t.Fatal(err)
	}
	saveMainSource(t, f.queries, f.resourceID, f.envID, acmeInstallation)
	second := newSharedOrg(t, f.tenant, acmeInstallation)
	const reinstalled = 303
	f.github.AddInstallation(reinstalled, acmeLogin, &githubtest.Repo{FullName: acmeRepo})

	if err := f.connect(t, f.owner(t), f.orgID, reinstalled); err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	moved, _ := savedSource(t, f.queries, f.resourceID, f.envID)
	kept, _ := savedSource(t, f.queries, second.resourceID, second.envID)
	if moved.InstallationID != reinstalled || kept.InstallationID != acmeInstallation {
		t.Fatalf("sources read through %d and %d, want %d and %d",
			moved.InstallationID, kept.InstallationID, reinstalled, acmeInstallation)
	}
	if listed := f.installations(t, second.owner(t), second.orgID); len(listed) != 1 ||
		listed[0].GetId() != acmeInstallation {
		t.Fatalf("the other organization's installations = %v, want its own kept", listed)
	}
}

func TestGitHubSourceCannotUseAnotherOrganizationsConnection(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	other := seedTenant(t, f.pool, f.queries, "rival@example.com", "rival")
	if err := f.connect(t, other.owner(t), other.orgID, acmeInstallation); err != nil {
		t.Fatal(err)
	}
	_, err := saveSource(t.Context(), f.queries, genDb.UpsertGitHubSourceParams{
		ResourceID: f.resourceID, EnvironmentID: f.envID, InstallationID: acmeInstallation,
		Repository: acmeRepo, Branch: defaultBranch, Folder: ".",
	})
	requireInstallationRequired(t, err)
}

func TestGitHubDisconnectRemovesOnlyTheOrganizationsConnectionAndSources(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	second := newSharedOrg(t, f.tenant, githubBuildInstallation)
	if _, err := f.pool.Exec(t.Context(), "UPDATE resources SET partial = 'web' WHERE id = $1",
		f.resourceID); err != nil {
		t.Fatal(err)
	}
	before := testResourceConfiguration(t, f.queries, f.resourceID, f.envID).Revision
	secondBefore := testResourceConfiguration(t, f.queries, second.resourceID, second.envID).Revision
	recorded := len(dbtest.AuditRecords(t, f.pool))
	affected, err := NewGitHubServer(f.pool, f.queries, nil).ListInstallationSources(
		f.tenant.owner(t), &githubv1.ListInstallationSourcesRequest{
			OrgId: f.tenant.orgID.String(), InstallationId: githubBuildInstallation,
		})
	if err != nil || affected.GetTotalCount() != 1 || len(affected.GetSources()) != 1 ||
		affected.GetSources()[0].GetResourceId() != f.resourceID.String() {
		t.Fatalf("affected sources = %v (%v), want the organization's own", affected, err)
	}

	disconnect(t, f.tenant, githubBuildInstallation)

	if source, saved := savedSource(t, f.queries, f.resourceID, f.envID); saved {
		t.Fatalf("source after the disconnect = %+v", source)
	}
	if after := testResourceConfiguration(t, f.queries, f.resourceID, f.envID).Revision; after != before+1 {
		t.Fatalf("revision = %d, want %d", after, before+1)
	}
	live, err := listLiveDeploymentsForEnvironment(t.Context(), f.queries, f.resourceID, f.envID)
	if err != nil || len(live) != 1 {
		t.Fatalf("live deployments = %v (%v), want the running one", live, err)
	}
	if _, saved := savedSource(t, f.queries, second.resourceID, second.envID); !saved {
		t.Fatal("the other organization lost its source")
	}
	if after := testResourceConfiguration(
		t, f.queries, second.resourceID, second.envID,
	).Revision; after != secondBefore {
		t.Fatalf("the other organization's revision moved from %d to %d", secondBefore, after)
	}
	connections, err := f.queries.ListGitHubInstallations(t.Context(), second.orgID)
	if err != nil || len(connections) != 1 {
		t.Fatalf("the other organization's connections = %v (%v), want one", connections, err)
	}

	records := dbtest.AuditRecords(t, f.pool)[recorded:]
	if len(records) != 2 {
		t.Fatalf("%d audit records, want the resource's and the organization's", len(records))
	}
	source, org := records[0], records[1]
	if source.Action != audit.ResourceUpdated || *source.TargetID != f.resourceID ||
		*source.EnvironmentID != f.envID || !strings.Contains(string(source.Changes), acmeRepo) {
		t.Fatalf("resource record = %+v, changes %s", source, source.Changes)
	}
	if org.Action != audit.OrgUpdated || *org.OrgID != f.tenant.orgID ||
		!strings.Contains(string(org.Changes), `"before": "Acme"`) {
		t.Fatalf("organization record = %+v, changes %s", org, org.Changes)
	}

	_, err = NewGitHubServer(f.pool, f.queries, nil).DisconnectInstallation(
		f.tenant.owner(t), &githubv1.DisconnectInstallationRequest{
			OrgId: f.tenant.orgID.String(), InstallationId: githubBuildInstallation,
		})
	requireCode(t, err, connect.CodeNotFound, "a second disconnect")
}

func TestGitHubDisconnectNeedsOrganizationWrite(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	if err := f.connect(t, f.owner(t), f.orgID, acmeInstallation); err != nil {
		t.Fatal(err)
	}
	other := seedTenant(t, f.pool, f.queries, "rival@example.com", "rival")
	for name, ctx := range map[string]context.Context{
		"reader of the organization": scopedPrincipal(t, genDb.EntityTypeOrganization, f.orgID, genDb.ScopeRead),
		"workspace writer":           scopedPrincipal(t, genDb.EntityTypeWorkspace, f.workspaceID, genDb.ScopeWrite),
		"another organization owner": other.owner(t),
	} {
		_, err := f.server.DisconnectInstallation(ctx, &githubv1.DisconnectInstallationRequest{
			OrgId: f.orgID.String(), InstallationId: acmeInstallation,
		})
		requireCode(t, err, connect.CodePermissionDenied, name+" disconnecting")
		_, err = f.server.ListInstallationSources(ctx, &githubv1.ListInstallationSourcesRequest{
			OrgId: f.orgID.String(), InstallationId: acmeInstallation,
		})
		requireCode(t, err, connect.CodePermissionDenied, name+" listing sources")
	}
	if listed := f.installations(t, f.owner(t), f.orgID); len(listed) != 1 {
		t.Fatalf("installations = %v, want the connection kept", listed)
	}
}

func TestGitHubInstallationSourcesNamesWhatTheCallerReadsAndCountsAll(t *testing.T) {
	t.Parallel()
	f := newGitHubFixture(t)
	if err := f.connect(t, f.owner(t), f.orgID, acmeInstallation); err != nil {
		t.Fatal(err)
	}
	newSharedOrg(t, f.tenant, acmeInstallation)
	saveMainSource(t, f.queries, f.resourceID, f.envID, acmeInstallation)
	hidden := f.workspace(t, "hidden")
	for i := range maxInstallationSources {
		id := f.resource(t, hidden, fmt.Sprintf("svc-%d", i), &resourcev1.ServiceSpec{})
		saveMainSource(t, f.queries, id, f.defaultEnvironment(t, hidden), acmeInstallation)
	}
	list := func(scopes ...genDb.EntityScope) *githubv1.ListInstallationSourcesResponse {
		t.Helper()
		ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{Scopes: append(scopes, genDb.EntityScope{
			EntityType: genDb.EntityTypeOrganization, EntityID: f.orgID, Scope: genDb.ScopeWrite,
		})})
		got, err := f.server.ListInstallationSources(ctx, &githubv1.ListInstallationSourcesRequest{
			OrgId: f.orgID.String(), InstallationId: acmeInstallation,
		})
		if err != nil {
			t.Fatal(err)
		}
		if got.GetTotalCount() != maxInstallationSources+1 {
			t.Fatalf("total = %d, want %d", got.GetTotalCount(), maxInstallationSources+1)
		}
		return got
	}

	all := list(genDb.EntityScope{
		EntityType: genDb.EntityTypeOrganization, EntityID: f.orgID, Scope: genDb.ScopeRead,
	})
	if len(all.GetSources()) != maxInstallationSources {
		t.Fatalf("an organization reader gets %d sources, want %d", len(all.GetSources()), maxInstallationSources)
	}
	for _, grant := range []genDb.EntityScope{
		{EntityType: genDb.EntityTypeWorkspace, EntityID: f.workspaceID, Scope: genDb.ScopeRead},
		{EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeRead},
	} {
		name := grant.EntityType
		sources := list(grant).GetSources()
		if len(sources) != 1 {
			t.Fatalf("a %s reader gets %d sources, want 1", name, len(sources))
		}
		if got := sources[0]; got.GetResourceId() != f.resourceID.String() || got.GetResourceName() != testPartial ||
			got.GetResourceType() != resourcev1.ResourceType_RESOURCE_TYPE_SERVICE || got.GetWorkspaceName() != "ws" ||
			got.GetEnvironmentId() != f.envID.String() || got.GetEnvironmentName() == "" ||
			got.GetRepository() != acmeRepo {
			t.Fatalf("a %s reader gets %v", name, got)
		}
	}
	if sources := list().GetSources(); len(sources) != 0 {
		t.Fatalf("a caller who reads nothing gets %v", sources)
	}
}

func TestGitHubPushDeploysInEveryConnectedOrganization(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	second := newSharedOrg(t, f.tenant, githubBuildInstallation)
	delivery := uuid.New()
	for range 2 {
		f.deliver(t, gitHubEventPush, delivery, pushPayload("refs/heads/main"), pushSecret)
	}
	pushes := f.queuedPushes(t)
	queued := make([]uuid.UUID, 0, len(pushes))
	for _, args := range pushes {
		queued = append(queued, args.ResourceID)
	}
	if len(queued) != 2 || !slices.Contains(queued, f.resourceID) || !slices.Contains(queued, second.resourceID) {
		t.Fatalf("queued deploys of %v, want one of %s and one of %s", queued, f.resourceID, second.resourceID)
	}

	disconnect(t, second.tenant, githubBuildInstallation)
	f.work(t)
	if builds := f.pushBuilds(t); len(builds) != 1 {
		t.Fatalf("%d builds in the connected organization, want 1", len(builds))
	}
	var builds int
	if err := f.pool.QueryRow(t.Context(), "SELECT count(*) FROM builds WHERE resource_id = $1",
		second.resourceID).Scan(&builds); err != nil || builds != 0 {
		t.Fatalf("%d builds (%v) in the organization that disconnected before its push ran, want none", builds, err)
	}
}

func TestGitHubBuildQueuedBeforeADisconnectReadsNothing(t *testing.T) {
	t.Parallel()
	f := newGitHubBuildFixture(t)
	f.saveSource(t, ".", nil)
	f.repo.Archives[githubBuildSHA] = commitArchive(t, map[string]string{testDockerfile: "FROM busybox\n"})
	newSharedOrg(t, f.tenant, githubBuildInstallation)
	build := f.createGitHubBuild(t)
	disconnect(t, f.tenant, githubBuildInstallation)
	granted := len(f.host.Grants())

	f.work(t, build)

	if grants := f.host.Grants()[granted:]; len(grants) != 0 {
		t.Fatalf("GitHub tokens issued after the disconnect: %v", grants)
	}
	failed, err := f.queries.GetBuildByID(t.Context(), uuid.MustParse(build.GetId()))
	if err != nil {
		t.Fatal(err)
	}
	if failed.Status != genDb.BuildStatusFailed || failed.Message != errSourceDisconnected.Error() {
		t.Fatalf("build is %s: %q", failed.Status, failed.Message)
	}
	_, err = f.server.CreateGitHubBuild(f.ctx, &buildv1.CreateGitHubBuildRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
	})
	wantCode(t, err, connect.CodeFailedPrecondition)
}

func TestPlanAfterADisconnectNamesTheAccountToConnect(t *testing.T) {
	t.Parallel()
	f := newRepoPlanFixture(t)
	file := planFileHeader + repoFileWorker
	f.apply(t, file, nil)
	disconnect(t, f.tenant, acmeInstallation)

	_, err := f.plan(t, file)
	requireInstallationRequired(t, err)
	if want := "not connected to the GitHub account acme"; !strings.Contains(err.Error(), want) {
		t.Fatalf("plan = %v, want it to say %q", err, want)
	}
}

// secondPreviewOrg is a second organization connected to the installation whose workspace's base
// environment builds the worker.
func (f *pullRequestFixture) secondPreviewOrg(t *testing.T) (tn tenant, workspaceID uuid.UUID) {
	t.Helper()
	base, err := f.queries.GetEnvironmentByID(t.Context(), f.envID)
	if err != nil {
		t.Fatal(err)
	}
	tn = connectSecondOrg(t, f.tenant, acmeInstallation)
	return tn, f.cloneWorkspaceInto(t, tn.orgID, base.Slug)
}

func (f *pullRequestFixture) previewsIn(t *testing.T, workspaceID uuid.UUID) int {
	t.Helper()
	previews, err := f.queries.ListWorkspacePreviews(t.Context(), workspaceID)
	if err != nil {
		t.Fatal(err)
	}
	return len(previews)
}

// orgComment is the organization's comment on pull request 7, or empty.
func (f *pullRequestFixture) orgComment(orgID uuid.UUID) string {
	for _, comment := range f.github.Comments(acmeRepo, pullRequestNumber) {
		if body, found := strings.CutPrefix(comment.Body, previewCommentMarker(orgID)+"\n"); found {
			return body
		}
	}
	return ""
}

func TestPullRequestQueuesAnUpdatePerConnectedOrganization(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	second, _ := f.secondPreviewOrg(t)
	push := &pushFixture{webhook: f.webhook}
	status := push.deliver(t, gitHubEventPullRequest, uuid.New(), pullRequestPayload("opened", acmeRepo), pushSecret)
	if status != http.StatusAccepted {
		t.Fatalf("answered %d", status)
	}
	var orgs []string
	if err := f.pool.QueryRow(t.Context(), "SELECT array_agg(args->>'org_id') FROM river_job WHERE kind = $1",
		PullRequestPreviewArgs{}.Kind()).Scan(&orgs); err != nil {
		t.Fatal(err)
	}
	if len(orgs) != 2 || !slices.Contains(orgs, f.tenant.orgID.String()) ||
		!slices.Contains(orgs, second.orgID.String()) {
		t.Fatalf("queued updates for %v, want one for each organization", orgs)
	}
}

func TestPullRequestPreviewsOfTwoOrganizationsStayApart(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	f.worker.webURL = testDashboardURL
	base, err := f.queries.GetEnvironmentByID(t.Context(), f.envID)
	if err != nil {
		t.Fatal(err)
	}
	f.pushHead(t, "8888888888888888888888888888888888888888",
		planFileHeader+repoFileWorker+pullRequestExtra+"previews:\n  base: "+base.Slug+"\n")
	second, workspaceID := f.secondPreviewOrg(t)

	f.server.resolver = &workspaceRacingResolver{workspace: f.workspaceID(t)}
	if err = f.tryWork(t.Context(), pushLogin); !errors.Is(err, errImagesMoved) {
		t.Fatalf("the first organization's update = %v, want it to fail", err)
	}
	if err = f.tryWorkOrg(t.Context(), second.orgID, pushLogin); err != nil {
		t.Fatalf("the second organization's update: %v", err)
	}
	if got := f.previewsIn(t, workspaceID); got != 1 {
		t.Fatalf("the second organization has %d previews, want 1", got)
	}
	f.server.resolver = &fakeResolver{digest: testDigest}
	f.work(t)
	first, other := f.orgComment(f.tenant.orgID), f.orgComment(second.orgID)
	if !strings.Contains(first, "/org/"+f.tenant.orgID.String()+"/") || strings.Contains(first, second.orgID.String()) {
		t.Fatalf("the first organization's comment = %q", first)
	}
	if !strings.Contains(other, "/org/"+second.orgID.String()+"/") || strings.Contains(other, f.tenant.orgID.String()) {
		t.Fatalf("the second organization's comment = %q", other)
	}

	f.closePullRequest(t)
	f.work(t)
	if _, found := f.preview(t); found {
		t.Fatal("the first organization kept the closed pull request's preview")
	}
	if got := f.previewsIn(t, workspaceID); got != 1 {
		t.Fatalf("the first organization's update left the second %d previews, want 1", got)
	}
}

func TestPullRequestUpdateAfterADisconnectReadsNothingAndKeepsThePreview(t *testing.T) {
	t.Parallel()
	f := newPullRequestFixture(t)
	second, workspaceID := f.secondPreviewOrg(t)
	f.work(t)
	if err := f.tryWorkOrg(t.Context(), second.orgID, pushLogin); err != nil {
		t.Fatal(err)
	}
	disconnect(t, second, acmeInstallation)
	f.closePullRequest(t)
	granted := len(f.github.Grants())

	if err := f.tryWorkOrg(t.Context(), second.orgID, pushLogin); err != nil {
		t.Fatalf("the disconnected organization's update: %v", err)
	}
	if grants := f.github.Grants()[granted:]; len(grants) != 0 {
		t.Fatalf("GitHub tokens issued for the disconnected organization: %v", grants)
	}
	if got := f.previewsIn(t, workspaceID); got != 1 {
		t.Fatalf("the disconnected organization has %d previews, want its running one", got)
	}
	f.work(t)
	if _, found := f.preview(t); found {
		t.Fatal("the connected organization kept the closed pull request's preview")
	}
}

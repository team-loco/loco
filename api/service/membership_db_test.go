package service

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/validate"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/auth"
	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/interceptor"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/tvm"
	"github.com/team-loco/loco/gen/go/loco/admin/v1/adminv1connect"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	"github.com/team-loco/loco/gen/go/loco/environment/v1/environmentv1connect"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	"github.com/team-loco/loco/gen/go/loco/org/v1/orgv1connect"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/gen/go/loco/resource/v1/resourcev1connect"
	"github.com/team-loco/loco/gen/go/loco/token/v1/tokenv1connect"
	"github.com/team-loco/loco/gen/go/loco/user/v1/userv1connect"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
	"github.com/team-loco/loco/gen/go/loco/workspace/v1/workspacev1connect"
	"github.com/team-loco/loco/internal/rpc"
)

const (
	membershipSessionDuration = time.Hour
	membershipOrgName         = "acme"
	membershipSharedPath      = membershipOrgName + "/shared"
)

type membershipAPI struct {
	pool     *pgxpool.Pool
	queries  *genDb.Queries
	machine  *tvm.VendingMachine
	resolver *auth.Resolver
	url      string
}

type membershipUser struct {
	id      uuid.UUID
	subject string
	token   string
	clients *rpc.Clients
}

type membershipOrg struct {
	api     *membershipAPI
	owner   membershipUser
	orgID   string
	shared  string
	sibling string
}

func newMembershipAPI(t *testing.T) *membershipAPI {
	t.Helper()
	return newMembershipAPIWith(t, InvitationConfig{})
}

func newMembershipAPIWith(t *testing.T, invitations InvitationConfig) *membershipAPI {
	t.Helper()
	pool := dbtest.NewPool(t)
	queries := genDb.New(pool)
	machine := tvm.NewVendingMachine(queries, tvm.Config{
		MaxAPITokenDuration:         membershipSessionDuration,
		SessionAccessTokenDuration:  membershipSessionDuration,
		SessionRefreshTokenDuration: membershipSessionDuration,
		LastUsedUpdateInterval:      membershipSessionDuration,
	})
	server := connect.NewServer(
		interceptor.NewErrorInterceptor(),
		interceptor.NewContextInterceptor(0).Interceptor(),
		interceptor.NewAuthInterceptor(machine,
			auth.StreamConfig{Interval: time.Minute, Timeout: time.Second},
		).Elevations(pool, pool).Interceptor(),
		validate.NewServerInterceptor(),
	)
	orgs := NewOrgServer(pool, queries, invitations, limits.Defaults(), nil)
	orgv1connect.RegisterOrgServiceHandler(server, orgs)
	adminv1connect.RegisterOrgAdminServiceHandler(server, orgs)
	workspacev1connect.RegisterWorkspaceServiceHandler(
		server,
		NewWorkspaceServer(pool, queries, limits.Defaults(), nil),
	)
	users := NewUserServer(pool, queries, machine, configv1.DeploymentMode_DEPLOYMENT_MODE_MULTI_TENANT)
	userv1connect.RegisterUserServiceHandler(server, users)
	adminv1connect.RegisterUserAdminServiceHandler(server, users)
	adminv1connect.RegisterSystemRoleServiceHandler(server, NewSystemRoleServer(pool, queries))
	tokenv1connect.RegisterTokenServiceHandler(server, NewTokenServer(pool, queries, machine, limits.Defaults()))
	resources := NewResourceServer(
		pool,
		queries,
		testServiceDefaults(),
		time.Minute,
		limits.Defaults(),
		nil,
		nil,
		nil,
		nil,
	)
	resourcev1connect.RegisterResourceServiceHandler(server, resources)
	environmentv1connect.RegisterEnvironmentServiceHandler(
		server,
		NewEnvironmentServer(pool, queries, testKeys("k1"), limits.Defaults(), nil, nil),
	)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &membershipAPI{
		pool:     pool,
		queries:  queries,
		machine:  machine,
		resolver: openResolver(t, pool),
		url:      srv.URL,
	}
}

func (a *membershipAPI) signIn(t *testing.T, subject string) (genDb.User, []auth.ClaimedOrg) {
	t.Helper()
	user, claimed, err := a.resolver.Resolve(t.Context(), auth.Identity{
		Issuer: testIssuer, Subject: subject, Email: membershipEmail(subject), EmailVerified: true,
	})
	if err != nil {
		t.Fatalf("sign in %s: %v", subject, err)
	}
	return user, claimed
}

func membershipEmail(subject string) string {
	return subject + "@acme.test"
}

func (a *membershipAPI) signUp(t *testing.T, subject string) membershipUser {
	t.Helper()
	user, _ := a.signIn(t, subject)
	token, _, err := a.machine.IssueSession(t.Context(), user.ID, netip.Addr{}, "test")
	if err != nil {
		t.Fatalf("session for %s: %v", subject, err)
	}
	clients := rpc.NewHTTPClients(http.DefaultClient, a.url, token)
	return membershipUser{id: user.ID, subject: subject, token: token, clients: clients}
}

func newMembershipOrg(t *testing.T) *membershipOrg {
	t.Helper()
	return newInvitationOrg(t)
}

func newMembershipOrgWith(t *testing.T, invitations InvitationConfig) *membershipOrg {
	t.Helper()
	api := newMembershipAPIWith(t, invitations)
	owner := api.signUp(t, "owner")
	org, err := owner.clients.Org.CreateOrg(t.Context(), &orgv1.CreateOrgRequest{Name: new(membershipOrgName)})
	if err != nil {
		t.Fatalf("create org: %v", err)
	}
	o := &membershipOrg{api: api, owner: owner, orgID: org.GetOrgId()}
	o.shared = o.createWorkspace(t, "shared")
	o.sibling = o.createWorkspace(t, "sibling")
	return o
}

func (o *membershipOrg) createWorkspace(t *testing.T, name string) string {
	t.Helper()
	ws, err := o.owner.clients.Workspace.CreateWorkspace(t.Context(), &workspacev1.CreateWorkspaceRequest{
		OrgId: o.orgID, Name: name,
	})
	if err != nil {
		t.Fatalf("create workspace %s: %v", name, err)
	}
	return ws.GetWorkspaceId()
}

func (o *membershipOrg) addOrgMember(t *testing.T, user membershipUser) {
	t.Helper()
	o.invite(t, membershipEmail(user.subject))
	if _, claimed := o.api.signIn(t, user.subject); len(claimed) != 1 || claimed[0].OrgID.String() != o.orgID {
		t.Fatalf("%s accepted %+v, want the invitation to %s", user.subject, claimed, o.orgID)
	}
}

func (o *membershipOrg) grantWorkspace(t *testing.T, user membershipUser, workspaceID string) {
	t.Helper()
	_, err := o.owner.clients.Workspace.CreateMember(t.Context(), &workspacev1.CreateMemberRequest{
		WorkspaceId: workspaceID, UserId: user.id.String(), Scopes: []string{genDb.ScopeRead, genDb.ScopeWrite},
	})
	if err != nil {
		t.Fatalf("grant workspace: %v", err)
	}
}

func userOrgIDs(t *testing.T, user membershipUser) []string {
	t.Helper()
	resp, err := user.clients.Org.ListUserOrgs(t.Context(), &orgv1.ListUserOrgsRequest{UserId: user.id.String()})
	if err != nil {
		t.Fatalf("list user orgs: %v", err)
	}
	ids := make([]string, 0, len(resp.GetOrgs()))
	for _, org := range resp.GetOrgs() {
		ids = append(ids, org.GetId())
	}
	return ids
}

func TestOrgMemberSeesOrgButNoWorkspace(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	member := o.api.signUp(t, "member")
	o.addOrgMember(t, member)
	ctx := t.Context()

	if ids := userOrgIDs(t, member); !slices.Equal(ids, []string{o.orgID}) {
		t.Fatalf("member orgs = %v, want [%s]", ids, o.orgID)
	}
	getOrg := &orgv1.GetOrgRequest{OrgId: o.orgID}
	if _, err := member.clients.Org.GetOrg(ctx, getOrg); err != nil {
		t.Fatalf("member get org: %v", err)
	}
	members, err := member.clients.Org.ListOrgMembers(ctx, &orgv1.ListOrgMembersRequest{OrgId: o.orgID})
	if err != nil {
		t.Fatalf("member list org members: %v", err)
	}
	scopesByUser := map[string][]string{}
	for _, m := range members.GetMembers() {
		scopesByUser[m.GetUser().GetId()] = m.GetScopes()
	}
	if got := scopesByUser[member.id.String()]; !slices.Equal(got, []string{genDb.ScopeMember}) {
		t.Fatalf("member scopes = %v", got)
	}
	if got := scopesByUser[o.owner.id.String()]; len(got) != 3 {
		t.Fatalf("owner scopes = %v", got)
	}

	for _, workspaceID := range []string{o.shared, o.sibling} {
		_, err = member.clients.Workspace.GetWorkspace(ctx, &workspacev1.GetWorkspaceRequest{WorkspaceId: workspaceID})
		if codeOf(err) != connect.CodePermissionDenied {
			t.Fatalf("member read workspace %s: %v", workspaceID, err)
		}
		_, err = member.clients.Resource.ListWorkspaceResources(ctx, &resourcev1.ListWorkspaceResourcesRequest{
			WorkspaceId: workspaceID,
		})
		if codeOf(err) != connect.CodePermissionDenied {
			t.Fatalf("member listed resources of %s: %v", workspaceID, err)
		}
	}
	_, err = member.clients.Workspace.CreateWorkspace(ctx, &workspacev1.CreateWorkspaceRequest{
		OrgId: o.orgID, Name: "mine",
	})
	if codeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("member created a workspace: %v", err)
	}
}

func TestOnlyOrgAdminsManageOrgMembers(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	member := o.api.signUp(t, "member")
	outsider := o.api.signUp(t, "outsider")
	o.addOrgMember(t, member)

	_, err := member.clients.Org.RemoveOrgMember(t.Context(), &orgv1.RemoveOrgMemberRequest{
		OrgId: o.orgID, UserId: o.owner.id.String(),
	})
	if codeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("member removed a member: %v", err)
	}
	_, err = outsider.clients.Org.ListOrgMembers(t.Context(), &orgv1.ListOrgMembersRequest{OrgId: o.orgID})
	if codeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("outsider listed members: %v", err)
	}
	_, err = o.owner.clients.Org.RemoveOrgMember(t.Context(), &orgv1.RemoveOrgMemberRequest{
		OrgId: o.orgID, UserId: o.owner.id.String(),
	})
	if codeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("owner removed themselves: %v", err)
	}
}

func TestRemoveOrgMemberRevokesTheirGrantsInTheOrg(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	member := o.api.signUp(t, "member")
	o.addOrgMember(t, member)
	o.grantWorkspace(t, member, o.shared)
	ctx := t.Context()

	other, err := member.clients.Org.CreateOrg(ctx, &orgv1.CreateOrgRequest{Name: new("member-org")})
	if err != nil {
		t.Fatalf("member creates own org: %v", err)
	}
	_, err = member.clients.Workspace.GetWorkspace(ctx, &workspacev1.GetWorkspaceRequest{WorkspaceId: o.shared})
	if err != nil {
		t.Fatalf("granted member read workspace: %v", err)
	}
	resourceID := o.sharedResource(t, "svc")
	err = o.api.queries.AddUserScope(ctx, genDb.AddUserScopeParams{
		UserID: member.id, EntityType: genDb.EntityTypeResource, EntityID: resourceID, Scope: genDb.ScopeRead,
	})
	if err != nil {
		t.Fatalf("grant resource: %v", err)
	}

	_, err = o.owner.clients.Org.RemoveOrgMember(ctx, &orgv1.RemoveOrgMemberRequest{
		OrgId: o.orgID, UserId: member.id.String(),
	})
	if err != nil {
		t.Fatalf("remove org member: %v", err)
	}

	_, err = member.clients.Workspace.GetWorkspace(ctx, &workspacev1.GetWorkspaceRequest{WorkspaceId: o.shared})
	if codeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("removed member still reads the workspace: %v", err)
	}
	if ids := userOrgIDs(t, member); !slices.Equal(ids, []string{other.GetOrgId()}) {
		t.Fatalf("removed member orgs = %v, want only [%s]", ids, other.GetOrgId())
	}
	remaining, err := o.api.queries.GetUserScopes(ctx, member.id)
	if err != nil {
		t.Fatalf("scopes: %v", err)
	}
	for _, scope := range remaining {
		if scope.EntityID.String() == o.orgID || scope.EntityID.String() == o.shared || scope.EntityID == resourceID {
			t.Fatalf("grant left behind: %+v", scope)
		}
	}
}

func TestWorkspaceOnlyMemberListsWorkspaceUnderItsOrg(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	member := o.api.signUp(t, "member")
	o.addOrgMember(t, member)
	o.grantWorkspace(t, member, o.shared)
	workspaceClient := rpc.ForHost(o.api.url, member.token).Workspace

	listed, err := workspaceClient.ListUserWorkspaces(t.Context(), &workspacev1.ListUserWorkspacesRequest{})
	if err != nil {
		t.Fatalf("list workspaces: %v", err)
	}
	workspaces := listed.GetWorkspaces()
	i := slices.IndexFunc(workspaces, func(ws *workspacev1.Workspace) bool {
		return ws.GetOrgName()+"/"+ws.GetName() == membershipSharedPath
	})
	if i < 0 || workspaces[i].GetId() != o.shared {
		t.Fatalf("workspaces = %v, want %s with id %s", workspaceNames(workspaces), membershipSharedPath, o.shared)
	}
}

func workspaceNames(list []*workspacev1.Workspace) []string {
	names := make([]string, len(list))
	for i, ws := range list {
		names[i] = ws.GetOrgName() + "/" + ws.GetName()
	}
	slices.Sort(names)
	return names
}

func TestCreateMemberRequiresOrgMembership(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	outsider := o.api.signUp(t, "outsider")
	request := &workspacev1.CreateMemberRequest{
		WorkspaceId: o.shared, UserId: outsider.id.String(), Scopes: []string{genDb.ScopeRead},
	}

	_, err := o.owner.clients.Workspace.CreateMember(t.Context(), request)
	if codeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("granted a workspace to a non-member: %v", err)
	}
	remaining, err := o.api.queries.GetUserScopes(t.Context(), outsider.id)
	if err != nil {
		t.Fatalf("scopes: %v", err)
	}
	for _, scope := range remaining {
		if scope.EntityType == genDb.EntityTypeWorkspace {
			t.Fatalf("rejected grant left a scope: %+v", scope)
		}
	}

	unknown := &workspacev1.CreateMemberRequest{
		WorkspaceId: o.shared, UserId: uuid.NewString(), Scopes: []string{genDb.ScopeRead},
	}
	_, err = o.owner.clients.Workspace.CreateMember(t.Context(), unknown)
	if codeOf(err) != connect.CodeNotFound {
		t.Fatalf("granted a workspace to an unknown user: %v", err)
	}

	o.addOrgMember(t, outsider)
	if _, err = o.owner.clients.Workspace.CreateMember(t.Context(), request); err != nil {
		t.Fatalf("grant to org member: %v", err)
	}
}

func TestWorkspaceOnlyMemberSeesOnlyTheirWorkspace(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	member := o.api.signUp(t, "member")
	o.addOrgMember(t, member)
	ctx := t.Context()

	listed, err := member.clients.Workspace.ListOrgWorkspaces(
		ctx,
		&workspacev1.ListOrgWorkspacesRequest{OrgId: o.orgID},
	)
	if err != nil || len(listed.GetWorkspaces()) != 0 {
		t.Fatalf("member without grants listed %v (%v)", workspaceNames(listed.GetWorkspaces()), err)
	}

	o.grantWorkspace(t, member, o.shared)

	if ids := userOrgIDs(t, member); !slices.Equal(ids, []string{o.orgID}) {
		t.Fatalf("member orgs = %v, want [%s]", ids, o.orgID)
	}
	listed, err = member.clients.Workspace.ListOrgWorkspaces(ctx, &workspacev1.ListOrgWorkspacesRequest{OrgId: o.orgID})
	if err != nil {
		t.Fatalf("member list org workspaces: %v", err)
	}
	if got := workspaceNames(listed.GetWorkspaces()); !slices.Equal(got, []string{membershipSharedPath}) {
		t.Fatalf("member org workspaces = %v", got)
	}
	mine, err := member.clients.Workspace.ListUserWorkspaces(ctx, &workspacev1.ListUserWorkspacesRequest{})
	if err != nil {
		t.Fatalf("member list own workspaces: %v", err)
	}
	if got := workspaceNames(mine.GetWorkspaces()); !slices.Equal(got, []string{membershipSharedPath}) {
		t.Fatalf("member workspaces = %v", got)
	}
	shared, err := member.clients.Workspace.GetWorkspace(ctx, &workspacev1.GetWorkspaceRequest{WorkspaceId: o.shared})
	if err != nil || shared.GetWorkspace().GetOrgName() != membershipOrgName {
		t.Fatalf("member get shared = %+v (%v)", shared.GetWorkspace(), err)
	}

	_, err = member.clients.Workspace.GetWorkspace(ctx, &workspacev1.GetWorkspaceRequest{WorkspaceId: o.sibling})
	if codeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("member read sibling workspace: %v", err)
	}
	_, err = member.clients.Resource.ListWorkspaceResources(ctx, &resourcev1.ListWorkspaceResourcesRequest{
		WorkspaceId: o.sibling,
	})
	if codeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("member listed sibling resources: %v", err)
	}
}

func TestResourceReaderListsOnlyTheNameOfTheirResourcesWorkspace(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	member := o.api.signUp(t, "member")
	o.addOrgMember(t, member)
	ctx := t.Context()
	_, err := o.owner.clients.Workspace.UpdateWorkspace(ctx, &workspacev1.UpdateWorkspaceRequest{
		WorkspaceId: o.shared, Description: new("private notes"),
	})
	if err != nil {
		t.Fatalf("describe workspace: %v", err)
	}
	resourceID := o.sharedResource(t, "api")
	if err := o.api.queries.AddUserScope(ctx, genDb.AddUserScopeParams{
		UserID: member.id, EntityType: genDb.EntityTypeResource, EntityID: resourceID, Scope: genDb.ScopeRead,
	}); err != nil {
		t.Fatalf("grant resource: %v", err)
	}

	search := func(query string) ([]*workspacev1.Workspace, int32) {
		t.Helper()
		listed, err := member.clients.Workspace.ListOrgWorkspaces(ctx, &workspacev1.ListOrgWorkspacesRequest{
			OrgId: o.orgID, Query: query, IncludeTotalCount: true,
		})
		if err != nil {
			t.Fatalf("list org workspaces: %v", err)
		}
		return listed.GetWorkspaces(), listed.GetTotalCount()
	}
	list := func() []*workspacev1.Workspace {
		t.Helper()
		workspaces, _ := search("")
		return workspaces
	}
	workspaces := list()
	if got := workspaceNames(workspaces); !slices.Equal(got, []string{membershipSharedPath}) {
		t.Fatalf("resource reader org workspaces = %v", got)
	}
	shared := workspaces[0]
	if shared.GetId() != o.shared || shared.GetOrgId() != o.orgID || shared.GetDescription() != "" ||
		shared.GetCreatedBy() != "" || shared.GetCreatedAt() != nil || shared.GetUpdatedAt() != nil {
		t.Fatalf("resource reader got workspace details: %+v", shared)
	}
	if found, total := search("private"); len(found) != 0 || total != 0 {
		t.Fatalf("resource reader found %d workspaces (total %d) by their hidden description", len(found), total)
	}

	o.grantWorkspace(t, member, o.shared)
	if shared = list()[0]; shared.GetDescription() != "private notes" || shared.GetCreatedBy() != o.owner.id.String() {
		t.Fatalf("workspace reader got %+v, want the full workspace", shared)
	}
	if found, total := search("private"); len(found) != 1 || total != 1 {
		t.Fatalf("workspace reader found %d workspaces (total %d) by description, want 1", len(found), total)
	}
}

func TestOrgReaderSeesEveryWorkspaceInTheOrg(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	_, err := o.owner.clients.Workspace.CreateWorkspace(t.Context(), &workspacev1.CreateWorkspaceRequest{
		OrgId: o.orgID, Name: "ungranted",
	})
	if err != nil {
		t.Fatalf("seed workspace: %v", err)
	}
	want := []string{membershipSharedPath, membershipOrgName + "/sibling", membershipOrgName + "/ungranted"}

	listed, err := o.owner.clients.Workspace.ListOrgWorkspaces(t.Context(), &workspacev1.ListOrgWorkspacesRequest{
		OrgId: o.orgID,
	})
	if err != nil {
		t.Fatalf("owner list org workspaces: %v", err)
	}
	if got := workspaceNames(listed.GetWorkspaces()); !slices.Equal(got, want) {
		t.Fatalf("owner org workspaces = %v", got)
	}
	mine, err := o.owner.clients.Workspace.ListUserWorkspaces(t.Context(), &workspacev1.ListUserWorkspacesRequest{})
	if err != nil {
		t.Fatalf("owner list own workspaces: %v", err)
	}
	if got := workspaceNames(mine.GetWorkspaces()); !slices.Equal(got, want) {
		t.Fatalf("owner workspaces = %v", got)
	}
}

// sharedResource creates a service in the shared workspace as the owner.
func (o *membershipOrg) sharedResource(t *testing.T, name string) uuid.UUID {
	t.Helper()
	created, err := o.owner.clients.Resource.CreateResource(t.Context(), &resourcev1.CreateResourceRequest{
		WorkspaceId:   o.shared,
		EnvironmentId: testDefaultEnvironment(t, o.api.queries, uuid.MustParse(o.shared)).String(),
		Name:          name,
		Type:          resourcev1.ResourceType_RESOURCE_TYPE_SERVICE,
		Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Service{Service: &resourcev1.ServiceSpec{
			Regions: map[string]*resourcev1.RegionTarget{testRegion: {Enabled: true}},
		}}},
	})
	if err != nil {
		t.Fatalf("create resource %s: %v", name, err)
	}
	return uuid.MustParse(created.GetResourceId())
}

func TestListOrgWorkspacesCountsContentsOfReadableWorkspaces(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	member := o.api.signUp(t, "member")
	reader := o.api.signUp(t, "reader")
	o.addOrgMember(t, member)
	o.addOrgMember(t, reader)
	ctx := t.Context()
	o.grantWorkspace(t, member, o.shared)
	resourceID := o.sharedResource(t, "api")
	o.sharedResource(t, "worker")
	if err := o.api.queries.AddUserScope(ctx, genDb.AddUserScopeParams{
		UserID: reader.id, EntityType: genDb.EntityTypeResource, EntityID: resourceID, Scope: genDb.ScopeRead,
	}); err != nil {
		t.Fatalf("grant resource: %v", err)
	}
	sharedID := uuid.MustParse(o.shared)
	if _, err := o.api.queries.CreateEnvironment(ctx, genDb.CreateEnvironmentParams{
		ID: uuid.Must(uuid.NewV7()), WorkspaceID: sharedID, Slug: stagingName, Name: stagingName,
	}); err != nil {
		t.Fatalf("create environment: %v", err)
	}
	if _, err := o.api.queries.CreateWebhook(ctx, genDb.CreateWebhookParams{
		ID: uuid.New(), Kind: genDb.WebhookKindWorkspace, WorkspaceID: new(sharedID), Name: "deploys", Url: receiverURL,
		Provider: "generic", KekID: "k1", WrappedDek: []byte{1}, Secret: []byte{1}, EventTypes: []string{},
	}); err != nil {
		t.Fatalf("create webhook: %v", err)
	}

	type counts struct {
		set                                        bool
		resources, members, environments, webhooks int32
	}
	list := func(user membershipUser) map[string]counts {
		t.Helper()
		listed, err := user.clients.Workspace.ListOrgWorkspaces(ctx, &workspacev1.ListOrgWorkspacesRequest{
			OrgId: o.orgID,
		})
		if err != nil {
			t.Fatalf("%s list org workspaces: %v", user.subject, err)
		}
		got := map[string]counts{}
		for _, ws := range listed.GetWorkspaces() {
			message := ws.ProtoReflect()
			fields := message.Descriptor().Fields()
			set := message.Has(fields.ByName("resource_count")) && message.Has(fields.ByName("member_count")) &&
				message.Has(fields.ByName("environment_count")) && message.Has(fields.ByName("webhook_count"))
			got[ws.GetId()] = counts{
				set, ws.GetResourceCount(), ws.GetMemberCount(), ws.GetEnvironmentCount(), ws.GetWebhookCount(),
			}
		}
		return got
	}
	want := func(user membershipUser, workspaceID string, want counts) {
		t.Helper()
		want.set = true
		if got := list(user)[workspaceID]; got != want {
			t.Fatalf("%s sees %s counts %+v, want %+v", user.subject, workspaceID, got, want)
		}
	}

	want(o.owner, o.shared, counts{resources: 2, members: 2, environments: 2, webhooks: 1})
	want(o.owner, o.sibling, counts{resources: 0, members: 1, environments: 1, webhooks: 0})
	want(member, o.shared, counts{resources: 2, members: 2, environments: 2, webhooks: 1})
	if _, ok := list(member)[o.sibling]; ok {
		t.Fatal("member listed the sibling workspace")
	}
	if got, ok := list(reader)[o.shared]; !ok || got.set {
		t.Fatalf("resource reader sees shared counts %+v, want none", got)
	}
	got, err := member.clients.Workspace.GetWorkspace(ctx, &workspacev1.GetWorkspaceRequest{WorkspaceId: o.shared})
	if err != nil {
		t.Fatalf("get workspace: %v", err)
	}
	if ws := got.GetWorkspace(); ws.EnvironmentCount == nil || ws.GetEnvironmentCount() != 2 ||
		ws.WebhookCount == nil || ws.GetWebhookCount() != 1 {
		t.Fatalf("get workspace counts %v environments and %v webhooks, want 2 and 1",
			ws.EnvironmentCount, ws.WebhookCount)
	}
}

func TestRemovingAMemberTwiceWritesOneAuditRecord(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	member := o.api.signUp(t, "member")
	o.addOrgMember(t, member)
	o.grantWorkspace(t, member, o.shared)
	remove := map[string]func() error{
		audit.MemberRemoved: func() error {
			_, err := o.owner.clients.Workspace.DeleteMember(t.Context(), &workspacev1.DeleteMemberRequest{
				WorkspaceId: o.shared, UserId: member.id.String(),
			})
			return err
		},
		audit.OrgMemberRemoved: func() error {
			_, err := o.owner.clients.Org.RemoveOrgMember(t.Context(), &orgv1.RemoveOrgMemberRequest{
				OrgId: o.orgID, UserId: member.id.String(),
			})
			return err
		},
	}
	for _, action := range []string{audit.MemberRemoved, audit.OrgMemberRemoved} {
		for range 2 {
			if err := remove[action](); err != nil {
				t.Fatalf("%s: %v", action, err)
			}
		}
		var recorded int
		if err := o.api.pool.QueryRow(t.Context(), "SELECT count(*) FROM audit_log WHERE action = $1", action).
			Scan(&recorded); err != nil {
			t.Fatal(err)
		}
		if recorded != 1 {
			t.Errorf("%s records after removing twice = %d, want 1", action, recorded)
		}
	}
}

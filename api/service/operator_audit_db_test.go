package service

import (
	"context"
	"slices"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const operatorReason = "unpaid invoice"

// operatorContext is a request from a user who holds only the installation role.
func operatorContext(t *testing.T, role genDb.Scope) context.Context {
	t.Helper()
	id := uuid.New()
	return reqctx.WithPrincipal(t.Context(), reqctx.Principal{
		Entity:    genDb.Entity{Type: genDb.EntityTypeUser, ID: id},
		Scopes:    []genDb.EntityScope{{EntityType: genDb.EntityTypeSystem, Scope: role}},
		UserID:    id,
		ActorType: genDb.DeploymentActorTypeUser,
		ActorID:   id,
		Method:    genDb.DeploymentMethodWeb,
	})
}

// withInstallationRole adds the installation role to the principal of ctx.
func withInstallationRole(ctx context.Context, role genDb.Scope) context.Context {
	p, _ := reqctx.PrincipalFrom(ctx)
	p.Scopes = append(slices.Clip(p.Scopes), genDb.EntityScope{
		EntityType: genDb.EntityTypeSystem, Scope: role,
	})
	return reqctx.WithPrincipal(ctx, p)
}

func TestOperatorChangeIsMarkedInTheOrganizationsLog(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	orgs := NewOrgServer(f.pool, f.queries, InvitationConfig{}, limits.Defaults(), nil)
	if _, err := orgs.SuspendOrg(
		operatorContext(t, genDb.ScopeAdmin),
		&orgv1.SuspendOrgRequest{OrgId: f.orgID, Reason: operatorReason},
	); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	list := listOrgAudit(t, f, f.owner, &auditv1.ListAuditRequest{OrgId: f.orgID})
	suspended := recordOf(list, audit.OrgSuspended)
	if suspended == nil || !suspended.GetActedAsOperator() {
		t.Fatalf("org.suspended = %v, want one marked as an operator's", suspended)
	}
	if created := recordOf(list, audit.OrgCreated); created == nil || created.GetActedAsOperator() {
		t.Fatalf("org.created = %v, want one unmarked", created)
	}
}

func TestMemberChangeIsNotMarked(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	orgs := NewOrgServer(f.pool, f.queries, InvitationConfig{}, limits.Defaults(), nil)
	for name, ctx := range map[string]context.Context{
		"owner":                    f.owner,
		"owner who is an operator": withInstallationRole(f.owner, genDb.ScopeAdmin),
	} {
		if _, err := orgs.UpdateOrg(ctx, &orgv1.UpdateOrgRequest{OrgId: f.orgID, Name: new(name)}); err != nil {
			t.Fatalf("%s: update org: %v", name, err)
		}
	}
	updated := 0
	for _, e := range listOrgAudit(t, f, f.owner, &auditv1.ListAuditRequest{OrgId: f.orgID}) {
		if e.GetAction() == audit.OrgUpdated {
			updated++
			if e.GetActedAsOperator() {
				t.Fatalf("org.updated by a member is marked: %v", e)
			}
		}
	}
	if updated != 2 {
		t.Fatalf("org.updated events = %d, want 2", updated)
	}
}

func TestRequestMixingAnInstallationCheckAndAMemberChangeIsNotMarked(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	ctx := withInstallationRole(f.owner, genDb.ScopeAdmin)
	if err := authorizeSystem(ctx, authz.New(f.queries), actions.ListUsers); err != nil {
		t.Fatalf("installation check: %v", err)
	}
	orgs := NewOrgServer(f.pool, f.queries, InvitationConfig{}, limits.Defaults(), nil)
	if _, err := orgs.UpdateOrg(ctx, &orgv1.UpdateOrgRequest{OrgId: f.orgID, Name: new("renamed")}); err != nil {
		t.Fatalf("update org: %v", err)
	}
	updated := recordOf(listOrgAudit(t, f, f.owner, &auditv1.ListAuditRequest{OrgId: f.orgID}), audit.OrgUpdated)
	if updated == nil || updated.GetActedAsOperator() {
		t.Fatalf("org.updated = %v, want one unmarked", updated)
	}
}

func TestTokenActorsFollowTheirUser(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	orgs := NewOrgServer(f.pool, f.queries, InvitationConfig{}, limits.Defaults(), nil)
	asToken := func(ctx context.Context) context.Context {
		p, _ := reqctx.PrincipalFrom(ctx)
		p.ActorType, p.ActorID, p.Method = genDb.DeploymentActorTypeApiToken, uuid.New(), genDb.DeploymentMethodApiToken
		return reqctx.WithPrincipal(ctx, p)
	}
	rename := &orgv1.UpdateOrgRequest{OrgId: f.orgID, Name: new("by-member")}
	if _, err := orgs.UpdateOrg(asToken(f.owner), rename); err != nil {
		t.Fatalf("member token: %v", err)
	}
	if _, err := orgs.SuspendOrg(
		asToken(operatorContext(t, genDb.ScopeAdmin)), &orgv1.SuspendOrgRequest{OrgId: f.orgID, Reason: operatorReason},
	); err != nil {
		t.Fatalf("operator token: %v", err)
	}
	list := listOrgAudit(t, f, f.owner, &auditv1.ListAuditRequest{OrgId: f.orgID})
	if e := recordOf(list, audit.OrgUpdated); e == nil || e.GetActedAsOperator() {
		t.Fatalf("org.updated by a member's token = %v, want one unmarked", e)
	}
	if e := recordOf(list, audit.OrgSuspended); e == nil || !e.GetActedAsOperator() {
		t.Fatalf("org.suspended by an operator's token = %v, want one marked", e)
	}
}

func TestClusterChangesAreRecordedWithoutAnOrganization(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	ctx := operatorContext(t, genDb.ScopeAdmin)
	agent := testAgentConfig()
	server := NewClusterAdminServer(
		f.pool,
		f.queries,
		agent.JoinTokenTTL,
		agent.JoinTokenMaxTTL,
		testHeartbeatInterval,
		nil,
	)
	created, err := server.CreateCluster(ctx, &clusterv1.CreateClusterRequest{
		RequestId: uuid.NewString(), Name: "edge", Target: inRegion("local-1"),
	})
	if err != nil {
		t.Fatalf("create cluster: %v", err)
	}
	id := created.GetClusterId()
	if _, err = server.IssueJoinToken(ctx, &clusterv1.IssueJoinTokenRequest{ClusterId: id}); err != nil {
		t.Fatalf("issue join token: %v", err)
	}
	steps := []func() error{
		func() error {
			_, e := server.PauseCluster(ctx, &clusterv1.PauseClusterRequest{ClusterId: id})
			return e
		},
		func() error {
			_, e := server.ResumeCluster(ctx, &clusterv1.ResumeClusterRequest{ClusterId: id})
			return e
		},
		func() error {
			_, e := server.PauseCluster(ctx, &clusterv1.PauseClusterRequest{ClusterId: id})
			return e
		},
		func() error {
			_, e := server.RemoveCluster(ctx, &clusterv1.RemoveClusterRequest{ClusterId: id})
			return e
		},
		func() error {
			_, e := server.RestoreCluster(ctx, &clusterv1.RestoreClusterRequest{ClusterId: id})
			return e
		},
	}
	for i, step := range steps {
		if err = step(); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	want := []string{
		audit.ClusterRestored, audit.ClusterRemoved, audit.ClusterPaused, audit.ClusterResumed,
		audit.ClusterPaused, audit.ClusterTokenIssued, audit.ClusterTokenIssued, audit.ClusterCreated,
	}
	var got []string
	reader := operatorContext(t, genDb.ScopeAdmin)
	listed := listOrgAudit(t, f, reader, &auditv1.ListAuditRequest{InstallationOnly: true})
	for _, e := range listed {
		if e.GetOrgId() != "" || e.GetActedAsOperator() {
			t.Fatalf("installation event %v carries an organization or an operator mark", e)
		}
		if e.GetTarget().GetId() == id {
			got = append(got, e.GetAction())
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("cluster events = %v, want %v", got, want)
	}
}

func TestSystemReaderListsEveryOrganizationAndTheInstallation(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	other := seedTenant(t, f.pool, f.queries, "other@acme.test", "other")
	if err := audit.RecordSystem(t.Context(), f.queries, audit.Action{
		Name: audit.ClusterPaused, Target: audit.Target{Type: events.SubjectCluster, ID: new(uuid.New())},
	}); err != nil {
		t.Fatal(err)
	}
	reader := operatorContext(t, genDb.ScopeAdmin)
	all := dbtest.AuditRecords(t, f.pool)
	orgs := map[string]bool{}
	for _, e := range listOrgAudit(t, f, reader, &auditv1.ListAuditRequest{}) {
		orgs[e.GetOrgId()] = true
	}
	for _, id := range []string{f.orgID, other.orgID.String(), ""} {
		if !orgs[id] {
			t.Errorf("listing without an organization misses org %q: %v", id, orgs)
		}
	}
	var wantOther []string
	for _, e := range slices.Backward(all) {
		if e.OrgID != nil && *e.OrgID == other.orgID {
			wantOther = append(wantOther, e.Action)
		}
	}
	page := listOrgAudit(t, f, reader, &auditv1.ListAuditRequest{OrgId: other.orgID.String()})
	if !slices.Equal(auditActions(page), wantOther) || len(wantOther) == 0 {
		t.Errorf("organization filter returned %v, want %v", auditActions(page), wantOther)
	}
	installation := listOrgAudit(t, f, reader, &auditv1.ListAuditRequest{InstallationOnly: true})
	if len(installation) == 0 {
		t.Fatal("installation-only listing is empty")
	}
	for _, e := range installation {
		if e.GetOrgId() != "" {
			t.Errorf("installation-only listing returned %v", e)
		}
	}
	paged, err := f.audit.ListAudit(reader, &auditv1.ListAuditRequest{
		PageSize: 1, IncludeTotalCount: true, Query: "@type:org.created",
	})
	if err != nil {
		t.Fatal(err)
	}
	if paged.GetTotalCount() != 2 || len(paged.GetRecords()) != 1 {
		t.Fatalf("paged = %d of %d, want 1 of 2", len(paged.GetRecords()), paged.GetTotalCount())
	}
	if paged.GetNextPageToken() == "" {
		t.Fatal("paged has no next page token")
	}
	next, err := f.audit.ListAudit(reader, &auditv1.ListAuditRequest{
		PageSize: 1, Query: "@type:org.created", PageToken: paged.GetNextPageToken(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(next.GetRecords()) != 1 || next.GetNextPageToken() != "" {
		t.Fatalf("next page = %v, want the last record", next)
	}
	if next.GetRecords()[0].GetSeq() >= paged.GetRecords()[0].GetSeq() {
		t.Fatalf("next page seq %d, want below %d", next.GetRecords()[0].GetSeq(), paged.GetRecords()[0].GetSeq())
	}
}

func TestSystemListingNamesEachEventsOrganization(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	const name = "second"
	other := seedTenant(t, f.pool, f.queries, "second@acme.test", name)
	// An org.updated event records no name, so its name comes from the organization.
	recordAs(t, f.owner, f, other.orgID, nil)
	reader := operatorContext(t, genDb.ScopeAdmin)
	orgNames := func() map[string]string {
		names := map[string]string{}
		for _, e := range listOrgAudit(t, f, reader, &auditv1.ListAuditRequest{}) {
			names[e.GetAction()+" "+e.GetOrgId()] = e.GetOrgName()
		}
		return names
	}
	created, updated := audit.OrgCreated+" "+other.orgID.String(), audit.OrgUpdated+" "+other.orgID.String()
	if names := orgNames(); names[updated] != name || names[created] != name {
		t.Fatalf("names = %v, want %q on both", names, name)
	}
	if _, err := f.pool.Exec(t.Context(), "DELETE FROM organizations WHERE id = $1", other.orgID); err != nil {
		t.Fatal(err)
	}
	if names := orgNames(); names[updated] != "" || names[created] != name {
		t.Errorf("after deletion names = %v, want empty for org.updated and %q for org.created", names, name)
	}
	for _, e := range listOrgAudit(t, f, reader, &auditv1.ListAuditRequest{InstallationOnly: true}) {
		if e.GetOrgName() != "" {
			t.Errorf("installation event %v has an organization name", e)
		}
	}
}

func TestMemberCannotListInstallationEvents(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	if err := audit.RecordSystem(t.Context(), f.queries, audit.Action{
		Name: audit.ClusterPaused, Target: audit.Target{Type: events.SubjectCluster, ID: new(uuid.New())},
	}); err != nil {
		t.Fatal(err)
	}
	for _, e := range listOrgAudit(t, f, f.owner, &auditv1.ListAuditRequest{OrgId: f.orgID}) {
		if e.GetOrgId() == "" {
			t.Fatalf("a member sees the installation event %v", e)
		}
	}
	for name, req := range map[string]*auditv1.ListAuditRequest{
		"every organization": {},
		"installation only":  {InstallationOnly: true},
	} {
		_, err := f.audit.ListAudit(f.owner, req)
		if connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Errorf("%s: code = %v, want PermissionDenied", name, connect.CodeOf(err))
		}
	}
	_, err := f.audit.ListAudit(operatorContext(t, genDb.ScopeAdmin), &auditv1.ListAuditRequest{
		OrgId: f.orgID, InstallationOnly: true,
	})
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("installation_only with org_id: code = %v, want InvalidArgument", connect.CodeOf(err))
	}
}

func TestOwnerDeletingTheirOrganizationIsNotMarked(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	orgs := NewOrgServer(f.pool, f.queries, InvitationConfig{}, limits.Defaults(), nil)
	if _, err := orgs.DeleteOrg(f.owner, &orgv1.DeleteOrgRequest{OrgId: f.orgID}); err != nil {
		t.Fatalf("delete org: %v", err)
	}
	var deleted []genDb.AuditLog
	for _, e := range dbtest.AuditRecords(t, f.pool) {
		if e.Action == audit.OrgDeleted {
			deleted = append(deleted, e)
		}
	}
	if len(deleted) != 1 || deleted[0].ActedAsOperator {
		t.Fatalf("org.deleted events = %+v, want one unmarked", deleted)
	}
}

// recordAs records an organization change by the request's user, or by user when one is given.
func recordAs(
	t *testing.T, ctx context.Context, f *eventFixture, orgID uuid.UUID, user *uuid.UUID,
) genDb.AuditLog {
	t.Helper()
	action := audit.Action{
		Name: audit.OrgUpdated, OrgID: &orgID, Target: audit.Target{Type: events.SubjectOrg, ID: &orgID},
	}
	var err error
	if user == nil {
		err = audit.Record(ctx, f.queries, action)
	} else {
		err = audit.RecordUser(ctx, f.queries, *user, genDb.CredentialTypeSession, action)
	}
	if err != nil {
		t.Fatal(err)
	}
	all := dbtest.AuditRecords(t, f.pool)
	return all[len(all)-1]
}

func TestRecordMarkFollowsTheActingUsersRolesInTheRecordsOrganization(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	orgID := uuid.MustParse(f.orgID)
	workspaceID := f.tenant.workspace(t, "web")
	resourceID := f.tenant.resource(t, workspaceID, "svc", &resourcev1.ServiceSpec{})
	resolver := openResolver(t, f.pool)
	userWith := func(name string, entityType genDb.EntityType, entityID uuid.UUID) uuid.UUID {
		t.Helper()
		id := signUp(t, resolver, name, name+"@acme.test")
		if entityID != uuid.Nil {
			err := f.queries.AddUserScope(t.Context(), genDb.AddUserScopeParams{
				UserID: id, EntityType: entityType, EntityID: entityID, Scope: genDb.ScopeRead,
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	workspaceOnly := userWith("workspace-only", genDb.EntityTypeWorkspace, workspaceID)
	resourceOnly := userWith("resource-only", genDb.EntityTypeResource, resourceID)
	noRole := userWith("no-role", "", uuid.Nil)

	for name, tc := range map[string]struct {
		user   uuid.UUID
		marked bool
	}{
		"owner":          {f.tenant.ownerID, false},
		"workspace only": {workspaceOnly, false},
		"resource only":  {resourceOnly, false},
		"no role":        {noRole, true},
	} {
		asRequest := recordAs(t, scoped(t, f.queries, tc.user), f, orgID, nil)
		asActor := recordAs(t, t.Context(), f, orgID, &tc.user)
		if asRequest.ActedAsOperator != tc.marked || asActor.ActedAsOperator != tc.marked {
			t.Errorf("%s: marked = %v as the request's user, %v as an explicit actor; want %v",
				name, asRequest.ActedAsOperator, asActor.ActedAsOperator, tc.marked)
		}
	}
}

func TestOneRequestRecordingInTwoOrganizationsMarksEachByItsMembership(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	other := seedTenant(t, f.pool, f.queries, "other@acme.test", "other")
	if a := recordAs(t, f.owner, f, uuid.MustParse(f.orgID), nil); a.ActedAsOperator {
		t.Errorf("event in the owner's organization is marked: %+v", a)
	}
	if b := recordAs(t, f.owner, f, other.orgID, nil); !b.ActedAsOperator {
		t.Errorf("event in an organization the user is not in is unmarked: %+v", b)
	}
}

package service

import (
	"context"
	"net/netip"
	"slices"
	"testing"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
	"github.com/team-loco/loco/gen/go/loco/org/v1/orgv1connect"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	tokenv1 "github.com/team-loco/loco/gen/go/loco/token/v1"
)

const (
	auditClientIP  = "198.51.100.7"
	orgAdminReader = "organization admin"
)

// recordFromTheWeb records org.updated by the owner, as a request from auditClientIP.
func recordFromTheWeb(t *testing.T, f *eventFixture) {
	t.Helper()
	ctx := reqctx.WithRequest(f.owner, reqctx.Request{
		ID: "req-web", Procedure: orgv1connect.OrgServiceUpdateOrgProcedure,
		ClientIP: netip.MustParseAddr(auditClientIP), UserAgent: "Mozilla/5.0",
	})
	orgID := uuid.MustParse(f.orgID)
	if err := audit.Record(ctx, f.queries, audit.Action{
		Name: audit.OrgUpdated, OrgID: &orgID, Target: audit.Target{Type: events.SubjectOrg, ID: &orgID},
	}); err != nil {
		t.Fatal(err)
	}
}

func listOrgAudit(
	t *testing.T, f *eventFixture, ctx context.Context, req *auditv1.ListAuditRequest,
) []*auditv1.AuditRecord {
	t.Helper()
	resp, err := f.audit.ListAudit(ctx, req)
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}
	return resp.GetRecords()
}

func listOrgEvents(
	t *testing.T, f *eventFixture, ctx context.Context, req *eventv1.ListEventsRequest,
) []*eventv1.Event {
	t.Helper()
	resp, err := f.events.ListEvents(ctx, req)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	return resp.GetEvents()
}

func recordOf(records []*auditv1.AuditRecord, action string) *auditv1.AuditRecord {
	for _, r := range records {
		if r.GetAction() == action {
			return r
		}
	}
	return nil
}

func TestAuditAndEventsListOnlyTheirOwnKind(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	orgID := uuid.MustParse(f.orgID)
	if err := events.Observe(
		f.owner,
		f.queries,
		events.Observation{Type: events.BuildFailed, OrgID: &orgID},
	); err != nil {
		t.Fatal(err)
	}
	records := listOrgAudit(t, f, f.owner, &auditv1.ListAuditRequest{OrgId: f.orgID})
	if recordOf(records, audit.OrgCreated) == nil {
		t.Fatalf("audit = %v, want org.created", auditActions(records))
	}
	if recordOf(records, events.BuildFailed) != nil {
		t.Fatalf("audit = %v, want org.created and no build.failed", auditActions(records))
	}
	listed := listOrgEvents(t, f, f.owner, &eventv1.ListEventsRequest{OrgId: f.orgID})
	if got := eventTypes(listed); !slices.Equal(got, []string{events.BuildFailed}) {
		t.Fatalf("events = %v, want only build.failed", got)
	}
}

func TestAuditGoesToAdminsWithItsOrigin(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	recordFromTheWeb(t, f)
	for name, ctx := range map[string]context.Context{
		orgAdminReader:       f.owner,
		"installation admin": operatorContext(t, genDb.ScopeAdmin),
	} {
		updated := recordOf(listOrgAudit(t, f, ctx, &auditv1.ListAuditRequest{OrgId: f.orgID}), audit.OrgUpdated)
		if updated == nil {
			t.Fatalf("%s: no org.updated", name)
		}
		if updated.GetClientIp() != auditClientIP || updated.GetUserAgent() != "Mozilla/5.0" {
			t.Fatalf("%s: origin = %q %q, want the request's", name, updated.GetClientIp(), updated.GetUserAgent())
		}
		if updated.GetPrincipal().GetEmail() != auditOwnerEmail || updated.GetRequestId() != "req-web" {
			t.Fatalf("%s: record = %v", name, updated)
		}
	}
	reader := operatorContext(t, genDb.ScopeRead)
	for _, req := range []*adminv1.ListAuditRequest{{OrgId: f.orgID}, {}, {InstallationOnly: true}} {
		_, err := f.adminAudit.ListAudit(reader, req)
		wantCode(t, err, connect.CodePermissionDenied)
	}
}

func TestAuditIsClosedToWorkspaceAdmins(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	workspaceID := f.tenant.workspace(t, "web")
	admin := uuid.New()
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{
		Entity: genDb.Entity{Type: genDb.EntityTypeUser, ID: admin},
		Scopes: []genDb.EntityScope{
			{EntityType: genDb.EntityTypeOrganization, EntityID: uuid.MustParse(f.orgID), Scope: genDb.ScopeMember},
			{EntityType: genDb.EntityTypeWorkspace, EntityID: workspaceID, Scope: genDb.ScopeAdmin},
		},
		UserID: admin, ActorType: genDb.DeploymentActorTypeUser, ActorID: admin, Method: genDb.DeploymentMethodWeb,
	})
	for _, req := range []*auditv1.ListAuditRequest{
		{OrgId: f.orgID},
		{OrgId: f.orgID, WorkspaceId: workspaceID.String()},
	} {
		_, err := f.audit.ListAudit(ctx, req)
		wantCode(t, err, connect.CodePermissionDenied)
	}
}

func TestAWorkspaceFilterKeepsTheOrganizationsOwnRecords(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	recordFromTheWeb(t, f)
	orgID := uuid.MustParse(f.orgID)
	web, api := f.tenant.workspace(t, "web"), f.tenant.workspace(t, "api")
	for action, workspaceID := range map[string]uuid.UUID{audit.WorkspaceUpdated: web, audit.SecretSet: api} {
		if err := audit.Record(f.owner, f.queries, audit.Action{
			Name: action, OrgID: &orgID, WorkspaceID: &workspaceID,
			Target: audit.Target{Type: events.SubjectWorkspace, ID: &workspaceID},
		}); err != nil {
			t.Fatal(err)
		}
	}
	req := &auditv1.ListAuditRequest{OrgId: f.orgID, WorkspaceId: web.String()}
	got := auditActions(listOrgAudit(t, f, f.owner, req))
	if !slices.Contains(got, audit.OrgUpdated) || !slices.Contains(got, audit.WorkspaceUpdated) {
		t.Fatalf("web's audit = %v, want org.updated and web's workspace.updated", got)
	}
	if slices.Contains(got, audit.SecretSet) {
		t.Fatalf("web's audit = %v, want no record of the api workspace", got)
	}
}

func auditActions(records []*auditv1.AuditRecord) []string {
	out := make([]string, len(records))
	for i, r := range records {
		out[i] = r.GetAction()
	}
	return out
}

func TestDeletingAResourceRecordsTheRequestAndTheEvent(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	workspaceID := f.tenant.workspace(t, "web")
	resourceID := f.tenant.resource(t, workspaceID, planSvc, &resourcev1.ServiceSpec{})
	server := NewResourceServer(
		f.pool,
		f.queries,
		testServiceDefaults(),
		testClusterSilentAfter,
		limits.Defaults(),
		nil,
		nil,
		nil,
		BucketConfig{},
	)
	if _, err := server.DeleteResource(
		f.owner,
		&resourcev1.DeleteResourceRequest{ResourceId: resourceID.String()},
	); err != nil {
		t.Fatal(err)
	}
	deleted := listOrgEvents(t, f, f.owner, &eventv1.ListEventsRequest{
		OrgId: f.orgID, WorkspaceId: workspaceID.String(), Types: []string{events.ResourceDeleted},
	})
	if len(deleted) != 1 {
		t.Fatalf("resource.deleted events = %v, want one", deleted)
	}
	named := deleted[0].GetData().GetFields()[events.FieldName].GetStringValue()
	if deleted[0].GetSubjectId() != resourceID.String() || named != planSvc {
		t.Fatalf("resource.deleted = %v, want svc", deleted[0])
	}
	requested := recordOf(listOrgAudit(t, f, f.owner, &auditv1.ListAuditRequest{OrgId: f.orgID}), audit.ResourceDeleted)
	target := requested.GetTarget()
	if target.GetId() != resourceID.String() || target.GetName() != planSvc {
		t.Fatalf("%s target = %v, want svc", audit.ResourceDeleted, target)
	}
}

func TestATokenRevokingItselfStaysNamedInItsRecord(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	org := genDb.Entity{Type: genDb.EntityTypeOrganization, ID: uuid.MustParse(f.orgID)}
	server := NewTokenServer(f.pool, f.queries, f.machine, limits.Defaults())
	request := tokenRequest(org, genDb.ScopeRead, genDb.ScopeWrite, genDb.ScopeAdmin)
	if _, err := server.CreateToken(f.owner, request); err != nil {
		t.Fatal(err)
	}
	var tokenID uuid.UUID
	if err := f.pool.QueryRow(t.Context(), `SELECT id FROM api_tokens WHERE name = $1`, request.GetName()).
		Scan(&tokenID); err != nil {
		t.Fatal(err)
	}
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{
		Entity:    org,
		Scopes:    []genDb.EntityScope{{EntityType: org.Type, EntityID: org.ID, Scope: genDb.ScopeAdmin}},
		ActorType: genDb.DeploymentActorTypeApiToken, ActorID: tokenID, Method: genDb.DeploymentMethodApiToken,
	})
	if _, err := server.RevokeToken(ctx, &tokenv1.RevokeTokenRequest{
		Name: request.GetName(), EntityType: request.GetEntityType(), EntityId: request.GetEntityId(),
	}); err != nil {
		t.Fatal(err)
	}
	revoked := recordOf(listOrgAudit(t, f, f.owner, &auditv1.ListAuditRequest{OrgId: f.orgID}), audit.TokenRevoked)
	principal := revoked.GetPrincipal()
	if principal.GetId() != tokenID.String() || principal.GetName() != request.GetName() {
		t.Fatalf("token.revoked principal = %v, want the revoked token", principal)
	}
	if got := revoked.GetCredential().GetName(); got != request.GetName() {
		t.Fatalf("token.revoked credential = %q, want %q", got, request.GetName())
	}
	if got := revoked.GetTarget().GetId(); got != tokenID.String() {
		t.Fatalf("token.revoked target = %q, want %s", got, tokenID)
	}
}

func TestAuditKeepsADeletedResourcesHistoryUnderItsScope(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	workspaceID := f.tenant.workspace(t, "web")
	resourceID := f.tenant.resource(t, workspaceID, planSvc, &resourcev1.ServiceSpec{})
	server := NewResourceServer(
		f.pool,
		f.queries,
		testServiceDefaults(),
		testClusterSilentAfter,
		limits.Defaults(),
		nil,
		nil,
		nil,
		BucketConfig{},
	)
	if _, err := server.UpdateResource(f.owner, &resourcev1.UpdateResourceRequest{
		ResourceId: resourceID.String(), Description: new("storefront"),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := server.DeleteResource(
		f.owner,
		&resourcev1.DeleteResourceRequest{ResourceId: resourceID.String()},
	); err != nil {
		t.Fatal(err)
	}
	want := []string{audit.ResourceDeleted, audit.ResourceUpdated}
	for name, req := range map[string]*auditv1.ListAuditRequest{
		events.SubjectResource:  {OrgId: f.orgID, ResourceId: resourceID.String()},
		events.SubjectWorkspace: {OrgId: f.orgID, WorkspaceId: workspaceID.String()},
	} {
		got := auditActions(listOrgAudit(t, f, f.owner, req))
		for _, action := range want {
			if !slices.Contains(got, action) {
				t.Fatalf("%s filter = %v, want %s of the deleted resource", name, got, action)
			}
		}
	}
}

func listAdminAudit(
	t *testing.T,
	f *eventFixture,
	ctx context.Context,
	req *adminv1.ListAuditRequest,
) []*auditv1.AuditRecord {
	t.Helper()
	response, err := f.adminAudit.ListAudit(ctx, req)
	if err != nil {
		t.Fatalf("list admin audit: %v", err)
	}
	return response.GetRecords()
}

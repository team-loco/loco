package service

import (
	"context"
	"net/netip"
	"slices"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
	"github.com/team-loco/loco/gen/go/loco/org/v1/orgv1connect"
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
	if err := events.Record(f.owner, f.queries, events.Event{Type: events.BuildFailed, OrgID: &orgID}); err != nil {
		t.Fatal(err)
	}
	records := listOrgAudit(t, f, f.owner, &auditv1.ListAuditRequest{OrgId: f.orgID})
	if recordOf(records, audit.OrgCreated) == nil || recordOf(records, events.BuildFailed) != nil {
		t.Fatalf("audit = %v, want org.created and no build.failed", auditActions(records))
	}
	listed := listOrgEvents(t, f, f.owner, &eventv1.ListEventsRequest{OrgId: f.orgID})
	if got := eventTypes(listed); !slices.Equal(got, []string{events.BuildFailed}) {
		t.Fatalf("events = %v, want only build.failed", got)
	}
}

func TestAuditOriginGoesOnlyToAdmins(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	recordFromTheWeb(t, f)
	for _, reader := range []struct {
		name   string
		ctx    context.Context
		origin bool
	}{
		{orgAdminReader, f.owner, true},
		{"installation admin", operatorContext(t, genDb.ScopeAdmin), true},
		{"installation reader", operatorContext(t, genDb.ScopeRead), false},
	} {
		updated := recordOf(listOrgAudit(t, f, reader.ctx, &auditv1.ListAuditRequest{OrgId: f.orgID}), audit.OrgUpdated)
		if updated == nil {
			t.Fatalf("%s: no org.updated", reader.name)
		}
		got := updated.GetClientIp() == auditClientIP && updated.GetUserAgent() == "Mozilla/5.0"
		if got != reader.origin || !reader.origin && (updated.GetClientIp() != "" || updated.GetUserAgent() != "") {
			t.Fatalf("%s: origin = %q %q, want shown %v", reader.name, updated.GetClientIp(), updated.GetUserAgent(),
				reader.origin)
		}
		if updated.GetPrincipal().GetEmail() != auditOwnerEmail || updated.GetRequestId() != "req-web" {
			t.Fatalf("%s: record = %v", reader.name, updated)
		}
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
		{},
	} {
		_, err := f.audit.ListAudit(ctx, req)
		wantCode(t, err, connect.CodePermissionDenied)
	}
}

func auditActions(records []*auditv1.AuditRecord) []string {
	out := make([]string, len(records))
	for i, r := range records {
		out[i] = r.GetAction()
	}
	return out
}

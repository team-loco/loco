package service

import (
	"context"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectinprocess"
	"github.com/google/uuid"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"
	"github.com/team-loco/loco/gen/go/loco/admin/v1/adminv1connect"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
)

func TestAdminAuditSeparatesInstallationAndOrganizationRecords(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	recordFromTheWeb(t, f)
	cluster := uuid.New()
	if err := audit.RecordSystem(t.Context(), f.queries, audit.Action{
		Name: audit.ClusterPaused, Target: audit.Target{Type: events.SubjectCluster, ID: &cluster},
	}); err != nil {
		t.Fatal(err)
	}
	actions := []string{audit.ClusterPaused, audit.OrgUpdated}
	for _, caller := range []struct {
		name    string
		ctx     context.Context
		allowed bool
	}{
		{"installation admin", operatorContext(t, genDb.ScopeAdmin), true},
		{"installation reader", operatorContext(t, genDb.ScopeRead), false},
		{orgAdminReader, f.owner, false},
	} {
		t.Run(caller.name, func(t *testing.T) {
			principal, _ := reqctx.PrincipalFrom(caller.ctx)
			server := testEventServer(t, eventPrincipalInjector{principal}.Interceptor)
			adminv1connect.RegisterAuditAdminServiceHandler(server, f.adminAudit)
			client := adminv1connect.NewAuditAdminServiceClient(connect.NewClient(connectinprocess.New(server)))
			page, err := client.ListAudit(
				t.Context(),
				&adminv1.ListAuditRequest{InstallationOnly: true, Actions: actions},
			)
			if !caller.allowed {
				wantCode(t, err, connect.CodePermissionDenied)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(page.GetRecords()) != 1 || page.GetRecords()[0].GetAction() != audit.ClusterPaused {
				t.Fatalf("installation page: %v", page)
			}
			orgPage, err := client.ListAudit(t.Context(), &adminv1.ListAuditRequest{OrgId: f.orgID, Actions: actions})
			if err != nil {
				t.Fatal(err)
			}
			if len(orgPage.GetRecords()) != 1 || orgPage.GetRecords()[0].GetAction() != audit.OrgUpdated {
				t.Fatalf("org page: %v", orgPage)
			}
			_, err = f.audit.ListAudit(caller.ctx, &auditv1.ListAuditRequest{})
			wantCode(t, err, connect.CodeInvalidArgument)
		})
	}
}

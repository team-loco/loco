package audit

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/cmd/internal/clitest"
	"github.com/team-loco/loco/gen/go/loco/admin/v1/adminv1connect"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
)

type fakeAudit struct {
	adminv1connect.UnimplementedAuditAdminServiceHandler
	requests []*adminv1.ListAuditRequest
}

func (f *fakeAudit) ListAudit(
	_ context.Context, req *adminv1.ListAuditRequest,
) (*adminv1.ListAuditResponse, error) {
	f.requests = append(f.requests, req)
	at := timestamppb.New(timestamppb.Now().AsTime().UTC().Truncate(1e9))
	return &adminv1.ListAuditResponse{Records: []*auditv1.AuditRecord{
		{
			Action: "org.suspended", OrgId: "org-1", ActedAsOperator: true, OccurredAt: at,
			Principal: &auditv1.Principal{Type: "user", Email: "ops@loco.test"},
		},
		{Action: "cluster.paused", Principal: &auditv1.Principal{Type: "user", Name: "Ada"}, OccurredAt: at},
	}}, nil
}

func runAuditCmd(t *testing.T, fake *fakeAudit, args ...string) (string, error) {
	t.Helper()
	clitest.Session(t, func(server *connect.Server) {
		adminv1connect.RegisterAuditAdminServiceHandler(server, fake)
	})
	cmd := BuildAuditCmd()
	output := new(bytes.Buffer)
	cmd.SetOut(output)
	cmd.SetErr(output)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return output.String(), err
}

func TestAuditListsRecordsAndLabelsOperators(t *testing.T) {
	orgID, actorID := uuid.NewString(), uuid.NewString()
	fake := &fakeAudit{}
	output, err := runAuditCmd(t, fake, "--org", orgID, "--action", "org.suspended", "--action", "org.resumed",
		"--actor-type", "api_token", "--actor-id", actorID, "--limit", "5")
	if err != nil {
		t.Fatalf("audit: %v\n%s", err, output)
	}
	req := fake.requests[0]
	if req.GetOrgId() != orgID || !slices.Equal(req.GetActions(), []string{"org.suspended", "org.resumed"}) ||
		req.GetActorId() != actorID || req.GetActorType() != "api_token" || req.GetPageSize() != 5 ||
		req.GetInstallationOnly() {
		t.Fatalf("request = %v", req)
	}
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) != 3 {
		t.Fatalf("output = %q", output)
	}
	if !strings.HasPrefix(lines[0], "TIME") {
		t.Fatalf("header = %q", lines[0])
	}
	// Columns: time, action, organization, principal.
	operator := strings.Fields(lines[1])
	if operator[2] != "org-1" {
		t.Fatalf("operator row organization = %q in %q", operator[2], lines[1])
	}
	if got := strings.Join(operator[3:], " "); got != "ops@loco.test (Loco admin)" {
		t.Fatalf("operator row actor = %q", got)
	}
	installation := strings.Fields(lines[2])
	if installation[2] != "-" {
		t.Fatalf("installation row organization = %q in %q", installation[2], lines[2])
	}
	if got := strings.Join(installation[3:], " "); got != "Ada" {
		t.Fatalf("installation row actor = %q", got)
	}
}

func TestAuditInstallationOnlySendsTheFilter(t *testing.T) {
	fake := &fakeAudit{}
	if output, err := runAuditCmd(t, fake, "--installation-only"); err != nil {
		t.Fatalf("audit: %v\n%s", err, output)
	}
	if req := fake.requests[0]; !req.GetInstallationOnly() || req.GetOrgId() != "" {
		t.Fatalf("request = %v", req)
	}
}

func TestAuditRejectsAnOrganizationWithInstallationOnly(t *testing.T) {
	if _, err := runAuditCmd(t, &fakeAudit{}, "--installation-only", "--org", uuid.NewString()); err == nil {
		t.Fatal("audit accepted --org with --installation-only")
	}
}

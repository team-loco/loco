package apps

import (
	"testing"

	"connectrpc.com/connect/v2"

	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
)

// workspaceUpdated is the audit action of a workspace rename.
const workspaceUpdated = "workspace.updated"

func TestRefusedChangesFoldIntoOneDeniedAuditRecord(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	viewer := inviteLifecycleUser(t, p.User, w.OrgID, "denied-viewer@test.local")
	grantLifecycleWorkspace(t, w.ID, viewer.id, "read")
	for range 2 {
		_, err := viewer.session.Workspace.UpdateWorkspace(t.Context(), &workspacev1.UpdateWorkspaceRequest{
			WorkspaceId: w.ID, Name: new("renamed-by-viewer"),
		})
		if connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Fatalf("viewer rename = %v, want PermissionDenied", err)
		}
	}
	workspace, err := p.User.Workspace.GetWorkspace(t.Context(), &workspacev1.GetWorkspaceRequest{WorkspaceId: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	if workspace.GetWorkspace().GetName() == "renamed-by-viewer" {
		t.Fatal("a refused rename changed the workspace")
	}
	listed, err := p.User.Audit.ListAudit(t.Context(), &auditv1.ListAuditRequest{
		OrgId: w.OrgID, ActorId: viewer.id, Actions: []string{workspaceUpdated},
	})
	if err != nil {
		t.Fatal(err)
	}
	records := listed.GetRecords()
	if len(records) != 1 {
		t.Fatalf("denied records = %v, want one", records)
	}
	got := records[0]
	if got.GetAction() != workspaceUpdated || got.GetTarget().GetId() != w.ID {
		t.Fatalf("denied record = %v, want workspace.updated on %s", got, w.ID)
	}
	if got.GetPrincipal().GetId() != viewer.id {
		t.Fatalf("denied record principal = %v, want %s", got.GetPrincipal(), viewer.id)
	}
	if got.GetRepeatCount() != 2 {
		t.Fatalf("denied record repeat count = %d, want 2", got.GetRepeatCount())
	}
}

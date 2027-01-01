package apps

import (
	"context"
	"testing"
	"time"

	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
)

func TestWorkspaceAuditFollow(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	sibling := w.NewWorkspace(t, "follow-sibling")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	update := func(workspaceID, description string) {
		t.Helper()
		if _, err := p.User.Workspace.UpdateWorkspace(ctx, &workspacev1.UpdateWorkspaceRequest{
			WorkspaceId: workspaceID, Description: &description,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// check returns the workspaces of the records saved since request's cursor and moves the cursor past them.
	check := func(request *auditv1.ListAuditRequest) []string {
		t.Helper()
		page, err := p.User.Audit.ListAudit(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
		request.FollowCursor = page.GetFollowCursor()
		workspaces := make([]string, 0, len(page.GetRecords()))
		for _, record := range page.GetRecords() {
			workspaces = append(workspaces, record.GetWorkspaceId())
		}
		return workspaces
	}
	one := &auditv1.ListAuditRequest{
		OrgId: w.OrgID, WorkspaceId: w.ID, Actions: []string{workspaceUpdated}, IncludeFollowCursor: true,
	}
	all := &auditv1.ListAuditRequest{OrgId: w.OrgID, Actions: []string{workspaceUpdated}, IncludeFollowCursor: true}
	check(one)
	check(all)
	update(sibling.ID, "first")
	update(w.ID, "second")
	if got := check(one); len(got) != 1 || got[0] != w.ID {
		t.Fatalf("new records of workspace %s are of %v", w.ID, got)
	}
	if got := check(all); len(got) != 2 || got[0] != w.ID || got[1] != sibling.ID {
		t.Fatalf("new records of the organization are of %v, want %s then %s", got, w.ID, sibling.ID)
	}
	if got := check(all); len(got) != 0 {
		t.Fatalf("records came twice: %v", got)
	}
}

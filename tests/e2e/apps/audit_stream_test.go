package apps

import (
	"context"
	"testing"
	"time"

	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
)

func TestWorkspaceAuditStream(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	sibling := w.NewWorkspace(t, "stream-sibling")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	request := &auditv1.StreamAuditRequest{OrgId: w.OrgID, WorkspaceId: w.ID, Actions: []string{workspaceUpdated}}
	for _, workspace := range []string{sibling.ID, w.ID} {
		if _, err := p.User.Workspace.UpdateWorkspace(
			ctx,
			&workspacev1.UpdateWorkspaceRequest{WorkspaceId: workspace, Name: new("stream-updated")},
		); err != nil {
			t.Fatal(err)
		}
	}
	stream, err := p.User.Audit.StreamAudit(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	first, err := stream.Receive()
	if err != nil {
		t.Fatal(err)
	}
	if len(first.GetRecords()) != 1 || first.GetRecords()[0].GetWorkspaceId() != w.ID {
		t.Fatalf("batch = %v", first)
	}
	if err = stream.Close(); err != nil {
		t.Fatal(err)
	}
	request.Cursor = first.GetCursor()
	if _, err = p.User.Workspace.UpdateWorkspace(
		ctx,
		&workspacev1.UpdateWorkspaceRequest{WorkspaceId: w.ID, Name: new("stream-resumed")},
	); err != nil {
		t.Fatal(err)
	}
	resumed, err := p.User.Audit.StreamAudit(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	next, err := resumed.Receive()
	if err != nil {
		t.Fatal(err)
	}
	if len(next.GetRecords()) != 1 || next.GetRecords()[0].GetSeq() <= first.GetRecords()[0].GetSeq() {
		t.Fatalf("resumed = %v", next)
	}
	if err = resumed.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = p.User.Workspace.UpdateWorkspace(ctx, &workspacev1.UpdateWorkspaceRequest{
		WorkspaceId: sibling.ID, Description: new("organization subscription"),
	}); err != nil {
		t.Fatal(err)
	}
	organization, err := p.User.Audit.StreamAudit(ctx, &auditv1.StreamAuditRequest{
		OrgId: w.OrgID, Cursor: next.GetCursor(), Actions: []string{"workspace.updated"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer organization.Close()
	organizationBatch, err := organization.Receive()
	if err != nil {
		t.Fatal(err)
	}
	if len(organizationBatch.GetRecords()) != 1 || organizationBatch.GetRecords()[0].GetWorkspaceId() != sibling.ID {
		t.Fatalf("organization subscription = %v", organizationBatch)
	}
}

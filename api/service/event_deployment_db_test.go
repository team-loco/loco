package service

import (
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
)

func TestListEventsFiltersByDeployment(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	deploymentID, otherID := uuid.New(), uuid.New()
	for _, tc := range []struct {
		deployment uuid.UUID
		kind       string
	}{
		{deploymentID, events.DeploymentReady},
		{deploymentID, events.DeploymentFailed},
		{otherID, events.DeploymentReady},
	} {
		ev := events.Observation{
			Type:         tc.kind,
			ResourceID:   new(f.resourceID),
			DeploymentID: new(tc.deployment),
			SubjectType:  events.SubjectDeployment,
			SubjectID:    new(tc.deployment),
		}
		if err := events.Observe(f.owner, f.queries, ev); err != nil {
			t.Fatal(err)
		}
	}
	reader := scopedPrincipal(t, genDb.EntityTypeResource, f.resourceID, genDb.ScopeRead)
	resp, err := f.events.ListEvents(reader, &eventv1.ListEventsRequest{
		OrgId: f.orgID, ResourceId: f.resourceID.String(), DeploymentId: deploymentID.String(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.GetEvents()) != 2 {
		t.Fatalf("events=%d, want 2", len(resp.GetEvents()))
	}
	for _, ev := range resp.GetEvents() {
		if ev.GetDeploymentId() != deploymentID.String() {
			t.Fatalf("event of another deployment: %v", ev)
		}
	}

	_, err = f.events.ListEvents(
		scopedPrincipal(t, genDb.EntityTypeResource, f.otherResourceID, genDb.ScopeRead),
		&eventv1.ListEventsRequest{
			OrgId: f.orgID, ResourceId: f.resourceID.String(), DeploymentId: deploymentID.String(),
		},
	)
	if codeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("reader of a sibling resource=%v, want permission denied", err)
	}

	resp, err = f.events.ListEvents(
		scopedPrincipal(t, genDb.EntityTypeResource, f.otherResourceID, genDb.ScopeRead),
		&eventv1.ListEventsRequest{
			OrgId: f.orgID, ResourceId: f.otherResourceID.String(), DeploymentId: deploymentID.String(),
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.GetEvents()) != 0 {
		t.Fatalf("sibling resource sees %d events of the deployment", len(resp.GetEvents()))
	}
}

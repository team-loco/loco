package service

import (
	"slices"
	"testing"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
)

func TestTenantEventsRequireOrganizationEvenForSystemReader(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	recordEvents(t, f, events.BuildCreated)
	caller := operatorContext(t, genDb.ScopeRead)
	_, listErr := f.events.ListEvents(caller, &eventv1.ListEventsRequest{})
	if connect.CodeOf(listErr) != connect.CodeInvalidArgument {
		t.Fatalf("unscoped tenant list: %v", listErr)
	}
}

func TestAdminEventsRejectTenantGrants(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	if err := events.Observe(
		t.Context(),
		f.queries,
		events.Observation{Type: events.BuildCreated, OrgID: new(uuid.MustParse(f.orgID))},
	); err != nil {
		t.Fatal(err)
	}
	_, listErr := f.adminEvents.ListEvents(f.owner, &adminv1.ListEventsRequest{OrgId: f.orgID})
	if connect.CodeOf(listErr) != connect.CodePermissionDenied {
		t.Fatalf("tenant grant read admin history: %v", listErr)
	}
}

func TestAdminEventsReadTheRequestedScope(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	cluster := uuid.New()
	if err := events.Observe(t.Context(), f.queries, events.Observation{
		Type: events.ClusterSilent, SubjectType: events.SubjectCluster, SubjectID: &cluster,
		Producer: &events.Producer{Type: genDb.ProducerTypeAgent, ID: &cluster},
	}); err != nil {
		t.Fatal(err)
	}
	if err := events.Observe(
		t.Context(),
		f.queries,
		events.Observation{Type: events.BuildCreated, OrgID: &f.otherOrgID},
	); err != nil {
		t.Fatal(err)
	}
	caller := operatorContext(t, genDb.ScopeRead)
	for _, tc := range []struct {
		name          string
		request       *adminv1.ListEventsRequest
		organizations []string
	}{
		{"every organization", &adminv1.ListEventsRequest{}, []string{f.orgID, f.otherOrgID.String(), ""}},
		{"installation only", &adminv1.ListEventsRequest{InstallationOnly: true}, nil},
		{"organization filter", &adminv1.ListEventsRequest{OrgId: f.orgID}, nil},
		{"type filter", &adminv1.ListEventsRequest{Types: []string{events.ResourceRecovered}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := tc.request
			req.IncludeTotalCount, req.IncludeFacets = true, true
			listed, err := f.adminEvents.ListEvents(caller, req)
			if err != nil {
				t.Fatal(err)
			}
			if len(listed.GetEvents()) == 0 || int(listed.GetTotalCount()) != len(listed.GetEvents()) {
				t.Fatalf("empty or inconsistent history: %v", listed)
			}
			for _, org := range tc.organizations {
				if !slices.ContainsFunc(
					listed.GetEvents(),
					func(e *eventv1.Event) bool { return e.GetOrgId() == org },
				) {
					t.Fatalf("missing organization %q in global history: %v", org, listed)
				}
			}
			for _, entry := range listed.GetEvents() {
				if req.GetOrgId() != "" && entry.GetOrgId() != req.GetOrgId() {
					t.Fatalf("foreign organization event: %v", entry)
				}
				if req.GetInstallationOnly() && entry.GetOrgId() != "" {
					t.Fatalf("tenant event in installation history: %v", entry)
				}
				if len(req.GetTypes()) > 0 && !slices.Contains(req.GetTypes(), entry.GetType()) {
					t.Fatalf("unfiltered event: %v", entry)
				}
			}
		})
	}
}

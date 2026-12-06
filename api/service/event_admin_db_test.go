package service

import (
	"context"
	"slices"
	"testing"
	"time"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
)

func TestTenantEventsRequireOrganizationEvenForSystemReader(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	recordEvents(t, f, events.BuildCreated)
	publishEvents(t, f.pool)
	caller := operatorContext(t, genDb.ScopeRead)
	_, listErr := f.events.ListEvents(caller, &eventv1.ListEventsRequest{})
	if connect.CodeOf(listErr) != connect.CodeInvalidArgument {
		t.Fatalf("unscoped tenant list: %v", listErr)
	}
	principal, _ := reqctx.PrincipalFrom(caller)
	client := testEventClient(t, f.events, eventPrincipalInjector{principal}.Interceptor)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	stream, streamErr := client.StreamEvents(ctx, &eventv1.StreamEventsRequest{})
	if streamErr == nil {
		defer stream.Close()
		_, streamErr = stream.Receive()
	}
	if connect.CodeOf(streamErr) != connect.CodeInvalidArgument {
		t.Fatalf("unscoped tenant stream: %v", streamErr)
	}
	t.Logf("system-read caller on tenant API: list=%s stream=%s", connect.CodeOf(listErr), connect.CodeOf(streamErr))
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
	publishEvents(t, f.pool)
	_, listErr := f.adminEvents.ListEvents(f.owner, &adminv1.ListEventsRequest{OrgId: f.orgID})
	if connect.CodeOf(listErr) != connect.CodePermissionDenied {
		t.Fatalf("tenant grant read admin history: %v", listErr)
	}
	principal, _ := reqctx.PrincipalFrom(f.owner)
	client := testAdminEventClient(t, f.adminEvents, eventPrincipalInjector{principal}.Interceptor)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	stream, streamErr := client.StreamEvents(ctx, &adminv1.StreamEventsRequest{OrgId: f.orgID})
	if streamErr == nil {
		defer stream.Close()
		_, streamErr = stream.Receive()
	}
	if connect.CodeOf(streamErr) != connect.CodePermissionDenied {
		t.Fatalf("tenant grant opened admin stream: %v", streamErr)
	}
	t.Logf(
		"organization-admin caller on admin API: list=%s stream=%s",
		connect.CodeOf(listErr),
		connect.CodeOf(streamErr),
	)
}

func TestAdminEventSubscriptionsMatchListedScope(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	f.adminEvents.poll = time.Millisecond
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
	publishEvents(t, f.pool)
	caller := operatorContext(t, genDb.ScopeRead)
	principal, _ := reqctx.PrincipalFrom(caller)
	client := testAdminEventClient(t, f.adminEvents, eventPrincipalInjector{principal}.Interceptor)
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
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			stream, err := client.StreamEvents(ctx, &adminv1.StreamEventsRequest{
				OrgId:            req.GetOrgId(),
				InstallationOnly: req.GetInstallationOnly(),
				Types:            req.GetTypes(),
			})
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			batch, err := stream.Receive()
			if err != nil {
				t.Fatal(err)
			}
			if len(batch.GetEvents()) != len(listed.GetEvents()) {
				t.Fatalf("list=%d stream=%d", len(listed.GetEvents()), len(batch.GetEvents()))
			}
			for i, event := range batch.GetEvents() {
				if !proto.Equal(event, listed.GetEvents()[len(listed.GetEvents())-1-i]) {
					t.Fatalf("history/stream mismatch: %v", event)
				}
			}
		})
	}
}

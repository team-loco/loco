package service

import (
	"context"
	"encoding/base64"
	"slices"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
)

// eventFollower checks for the organization's new events, as a page does.
type eventFollower struct {
	f      *eventFixture
	req    *eventv1.ListEventsRequest
	cursor string
}

func followEvents(t *testing.T, f *eventFixture, req *eventv1.ListEventsRequest) *eventFollower {
	t.Helper()
	req.OrgId, req.IncludeFollowCursor = f.orgID, true
	page, err := f.events.ListEvents(f.owner, req)
	if err != nil {
		t.Fatal(err)
	}
	return &eventFollower{f: f, req: req, cursor: page.GetFollowCursor()}
}

func (e *eventFollower) check(t *testing.T) *eventv1.ListEventsResponse {
	t.Helper()
	e.req.FollowCursor = e.cursor
	page, err := e.f.events.ListEvents(e.f.owner, e.req)
	if err != nil {
		t.Fatal(err)
	}
	e.cursor = page.GetFollowCursor()
	return page
}

func (e *eventFollower) wantTypes(t *testing.T, want ...string) {
	t.Helper()
	if got := eventTypes(e.check(t).GetEvents()); !slices.Equal(got, want) {
		t.Fatalf("new events = %v, want %v", got, want)
	}
}

func (f *eventFixture) observe(t *testing.T, q genDb.Querier, types ...string) {
	t.Helper()
	orgID := uuid.MustParse(f.orgID)
	for _, kind := range types {
		if err := events.Observe(t.Context(), q, events.Observation{Type: kind, OrgID: &orgID}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFollowReportsAnEventWhoseTransactionEndsLate(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	follower := followEvents(t, f, &eventv1.ListEventsRequest{})
	slow, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f.observe(t, genDb.New(slow), events.BuildCreated)
	f.observe(t, f.queries, events.BuildStarted)
	follower.wantTypes(t, events.BuildStarted)
	follower.wantTypes(t)
	if err = slow.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	follower.wantTypes(t, events.BuildCreated)
	follower.wantTypes(t)
}

func TestFollowReturnsEveryEventOnceOverSeveralChecks(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	f.observe(t, f.queries, events.BuildCreated)
	follower := followEvents(t, f, &eventv1.ListEventsRequest{PageSize: 2})
	f.observe(t, f.queries, events.BuildStarted, events.BuildFailed, events.DeploymentCreated)
	follower.wantTypes(t, events.BuildFailed, events.BuildStarted)
	follower.wantTypes(t, events.DeploymentCreated)
	follower.wantTypes(t)
}

func TestFollowMovesItsFloorPastSettledEvents(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	follower := followEvents(t, f, &eventv1.ListEventsRequest{})
	empty := len(follower.cursor)
	f.observe(t, f.queries, events.BuildCreated, events.BuildStarted)
	follower.wantTypes(t, events.BuildStarted, events.BuildCreated)
	if len(follower.cursor) <= empty {
		t.Fatalf("cursor %q holds no recent event", follower.cursor)
	}
	if _, err := f.pool.Exec(t.Context(), `INSERT INTO events (type, org_id, producer_type, recorded_at)
		VALUES ('build.failed', $1, 'api', now() - interval '3 minutes')`, f.orgID); err != nil {
		t.Fatal(err)
	}
	follower.wantTypes(t, events.BuildFailed)
	if len(follower.cursor) != empty {
		t.Fatalf("cursor %q still holds settled events", follower.cursor)
	}
	follower.wantTypes(t)
}

func TestFollowFiltersAndCountsNewEvents(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	follower := followEvents(t, f, &eventv1.ListEventsRequest{
		PageSize: 1, Filter: &eventv1.EventFilter{Types: []string{events.BuildFailed}},
	})
	f.observe(t, f.queries, events.BuildFailed, events.BuildStarted, events.BuildFailed)
	follower.req.IncludeTotalCount = true
	page := follower.check(t)
	got := eventTypes(page.GetEvents())
	if !slices.Equal(got, []string{events.BuildFailed}) || page.GetTotalCount() != 2 {
		t.Fatalf("check = %v of %d, want one of the 2 failed builds", got, page.GetTotalCount())
	}
}

func TestFollowReadsOnlyTheRequestsScope(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	f.observe(t, f.queries, events.BuildCreated)
	recordEvents(t, f, events.AlertFiring)
	// Timeline 1 and floor 0: a cursor that has nothing.
	token := base64.RawURLEncoding.EncodeToString([]byte{1, 0})
	page, err := f.events.ListEvents(f.owner, &eventv1.ListEventsRequest{OrgId: f.orgID, FollowCursor: token})
	if err != nil {
		t.Fatal(err)
	}
	if got := eventTypes(page.GetEvents()); !slices.Equal(got, []string{events.BuildCreated}) {
		t.Fatalf("events = %v, want only the organization's", got)
	}
	_, err = f.events.ListEvents(
		f.owner, &eventv1.ListEventsRequest{OrgId: uuid.NewString(), FollowCursor: token},
	)
	if codeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("another organization's events: %v, want permission denied", err)
	}
}

func TestFollowReloadsAfterAFailover(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	follower := followEvents(t, f, &eventv1.ListEventsRequest{})
	raw, err := base64.RawURLEncoding.DecodeString(follower.cursor)
	if err != nil {
		t.Fatal(err)
	}
	raw[0]++ // The first number is the timeline.
	follower.cursor = base64.RawURLEncoding.EncodeToString(raw)
	if page := follower.check(t); !page.GetReload() || len(page.GetEvents()) != 0 {
		t.Fatalf("check on another timeline: reload %t with %d events", page.GetReload(), len(page.GetEvents()))
	}
	f.observe(t, f.queries, events.BuildCreated)
	if page := follower.check(t); page.GetReload() || len(page.GetEvents()) != 1 {
		t.Fatalf("check after the reload: reload %t with %d events", page.GetReload(), len(page.GetEvents()))
	}
}

func TestFollowRefusesABadCursor(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	valid := followEvents(t, f, &eventv1.ListEventsRequest{}).cursor
	for name, req := range map[string]*eventv1.ListEventsRequest{
		"malformed":         {FollowCursor: "AQ"},
		"with a page token": {FollowCursor: valid, PageToken: eventPosition(1).encode()},
		"with facets":       {FollowCursor: valid, IncludeFacets: true},
	} {
		req.OrgId = f.orgID
		if _, err := f.events.ListEvents(f.owner, req); codeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v, want invalid argument", name, err)
		}
	}
}

func TestFollowReportsAuditRecordsOfAWorkspaceAndItsOrganization(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	orgID := uuid.MustParse(f.orgID)
	workspaceID, other := uuid.New(), uuid.New()
	req := &auditv1.ListAuditRequest{
		OrgId: f.orgID, WorkspaceId: workspaceID.String(), IncludeFollowCursor: true,
	}
	check := func() []string {
		t.Helper()
		page, err := f.audit.ListAudit(f.owner, req)
		if err != nil {
			t.Fatal(err)
		}
		req.FollowCursor = page.GetFollowCursor()
		return auditActions(page.GetRecords())
	}
	check()
	record := func(ctx context.Context, action audit.Action) {
		t.Helper()
		if err := audit.Record(ctx, f.queries, action); err != nil {
			t.Fatal(err)
		}
	}
	record(f.owner, audit.Action{Name: audit.OrgUpdated, OrgID: &orgID})
	record(f.owner, audit.Action{Name: audit.WorkspaceUpdated, OrgID: &orgID, WorkspaceID: &workspaceID})
	record(f.owner, audit.Action{Name: audit.WorkspaceDeleted, OrgID: &orgID, WorkspaceID: &other})
	if got := check(); !slices.Equal(got, []string{audit.WorkspaceUpdated, audit.OrgUpdated}) {
		t.Fatalf("new records = %v", got)
	}
	if got := check(); len(got) != 0 {
		t.Fatalf("records came twice: %v", got)
	}
}

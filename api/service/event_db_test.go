package service

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"
	"github.com/team-loco/loco/gen/go/loco/admin/v1/adminv1connect"

	"connectrpc.com/connect/v2/connectinprocess"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/auth"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/pgnotify"
	"github.com/team-loco/loco/api/reqctx"
	"github.com/team-loco/loco/api/tvm"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
	"github.com/team-loco/loco/gen/go/loco/event/v1/eventv1connect"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
)

const auditOwnerEmail = "owner@acme.test"

type eventFixture struct {
	pool        *pgxpool.Pool
	queries     *genDb.Queries
	tenant      tenant
	machine     *tvm.VendingMachine
	events      *EventServer
	adminEvents *EventAdminServer
	audit       *AuditServer
	adminAudit  *AuditAdminServer
	owner       context.Context
	orgID       string
}

func scoped(t *testing.T, q genDb.Querier, userID uuid.UUID) context.Context {
	t.Helper()
	scopes, err := authz.New(q).UserScopes(t.Context(), userID)
	if err != nil {
		t.Fatalf("scopes: %v", err)
	}
	entity := genDb.Entity{Type: genDb.EntityTypeUser, ID: userID}
	return reqctx.WithPrincipal(t.Context(), reqctx.Principal{
		Entity: entity, Scopes: scopes, UserID: userID, SessionID: uuid.New(),
		ActorType: genDb.DeploymentActorTypeUser, ActorID: userID, Method: genDb.DeploymentMethodWeb,
	})
}

func newEventFixture(t *testing.T) *eventFixture {
	t.Helper()
	pool := dbtest.NewPool(t)
	queries := genDb.New(pool)
	machine := testMachine(queries)
	tn := seedTenant(t, pool, queries, auditOwnerEmail, "acme")
	eventNotifier := startRecordNotifier(t, pool, events.EventsChannel)
	auditNotifier := startRecordNotifier(t, pool, events.AuditChannel)
	return &eventFixture{
		pool:        pool,
		queries:     queries,
		tenant:      tn,
		machine:     machine,
		events:      NewEventServer(pool, queries, eventNotifier),
		adminEvents: NewEventAdminServer(pool, queries, eventNotifier),
		audit:       NewAuditServer(pool, queries, auditNotifier),
		adminAudit:  NewAuditAdminServer(NewAuditServer(pool, queries, auditNotifier)),
		owner:       tn.owner(t),
		orgID:       tn.orgID.String(),
	}
}

// startRecordNotifier listens on channel until the test ends, with a fallback poll longer than any test.
func startRecordNotifier(t *testing.T, pool *pgxpool.Pool, channel string) *pgnotify.Notifier {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	notifier := pgnotify.New(pool.Config().ConnConfig, channel, time.Hour)
	if err := notifier.Connect(ctx); err != nil {
		cancel()
		t.Fatalf("listen on %s: %v", channel, err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		notifier.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return notifier
}

func eventTypes(list []*eventv1.Event) []string {
	out := make([]string, len(list))
	for i, e := range list {
		out[i] = e.GetType()
	}
	return out
}

func TestSignupAndOrgCreationAreRecorded(t *testing.T) {
	f := newEventFixture(t)
	all := dbtest.AuditRecords(t, f.pool)
	if got := recordActions(all); !slices.Equal(got, []string{audit.UserCreated, audit.OrgCreated}) {
		t.Fatalf("audit records = %v, want user.created then org.created", got)
	}
	org := all[1]
	if org.OrgID == nil || org.OrgID.String() != f.orgID {
		t.Fatalf("org record scope = %v, want %s", org.OrgID, f.orgID)
	}
	if org.PrincipalType != genDb.PrincipalTypeUser {
		t.Fatalf("org record principal = %s, want user", org.PrincipalType)
	}
	if got := dbtest.Events(t, f.pool); len(got) != 0 {
		t.Fatalf("events = %+v, want none", got)
	}
}

func TestAuthorizeEventScopeForAnOrganization(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	scope, err := f.events.authorizeListScope(
		f.owner,
		&eventv1.ListEventsRequest{OrgId: f.orgID},
	)
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	want := eventScope{kind: eventScopeOrg, orgID: uuid.MustParse(f.orgID)}
	if !reflect.DeepEqual(scope, want) {
		t.Fatalf("scope = %+v, want %+v", scope, want)
	}
}

func TestListOrganizationAuditAuthorizationPagingAndFilter(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	orgID := uuid.MustParse(f.orgID)
	for range 5 {
		if recordErr := audit.Record(
			f.owner,
			f.queries,
			audit.Action{Name: audit.OrgUpdated, OrgID: &orgID},
		); recordErr != nil {
			t.Fatalf("record: %v", recordErr)
		}
	}

	first, err := f.audit.ListAudit(f.owner, &auditv1.ListAuditRequest{
		OrgId: f.orgID, PageSize: 4, IncludeTotalCount: true,
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if first.GetTotalCount() != 6 {
		t.Fatalf("total = %d, want 6", first.GetTotalCount())
	}
	if len(first.GetRecords()) != 4 || first.GetNextPageToken() == "" {
		t.Fatalf("first page = %v next=%q", auditActions(first.GetRecords()), first.GetNextPageToken())
	}
	second, err := f.audit.ListAudit(f.owner, &auditv1.ListAuditRequest{
		OrgId: f.orgID, PageSize: 4, PageToken: first.GetNextPageToken(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.GetRecords()) != 2 {
		t.Fatalf("second page = %v, want two records", auditActions(second.GetRecords()))
	}
	if second.GetNextPageToken() != "" || second.GetTotalCount() != 0 {
		t.Fatalf("second page token %q, count %d, want neither", second.GetNextPageToken(), second.GetTotalCount())
	}
	full, err := f.audit.ListAudit(f.owner, &auditv1.ListAuditRequest{OrgId: f.orgID, PageSize: 3})
	if err != nil || full.GetNextPageToken() == "" {
		t.Fatalf("first of two full pages: token %q (%v)", full.GetNextPageToken(), err)
	}
	last, err := f.audit.ListAudit(f.owner, &auditv1.ListAuditRequest{
		OrgId: f.orgID, PageSize: 3, PageToken: full.GetNextPageToken(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(last.GetRecords()) != 3 || last.GetNextPageToken() != "" {
		t.Fatalf("exactly full last page = %d records, token %q", len(last.GetRecords()), last.GetNextPageToken())
	}
	oldest := second.GetRecords()[1]
	if oldest.GetAction() != audit.OrgCreated {
		t.Fatalf("oldest record = %s, want %s", oldest.GetAction(), audit.OrgCreated)
	}
	if name := oldest.GetData().GetFields()["name"].GetStringValue(); name != membershipOrgName {
		t.Fatalf("oldest record name = %q, want %s", name, membershipOrgName)
	}
	if email := oldest.GetPrincipal().GetEmail(); email != auditOwnerEmail {
		t.Fatalf("oldest record principal = %q, want %s", email, auditOwnerEmail)
	}

	filtered, err := f.audit.ListAudit(f.owner, &auditv1.ListAuditRequest{
		OrgId: f.orgID, Actions: []string{audit.OrgCreated},
	})
	if err != nil || len(filtered.GetRecords()) != 1 {
		t.Fatalf("filtered = %v (%v)", auditActions(filtered.GetRecords()), err)
	}

	outsider, err := f.queries.CreateUser(t.Context(), genDb.CreateUserParams{Email: "outsider@acme.test"})
	if err != nil {
		t.Fatalf("outsider: %v", err)
	}
	if grantErr := f.queries.AddUserScope(t.Context(), genDb.AddUserScopeParams{
		UserID: outsider.ID, EntityType: genDb.EntityTypeOrganization, EntityID: orgID, Scope: genDb.ScopeRead,
	}); grantErr != nil {
		t.Fatalf("grant: %v", grantErr)
	}
	_, err = f.audit.ListAudit(scoped(t, f.queries, outsider.ID), &auditv1.ListAuditRequest{
		OrgId: f.orgID,
	})
	if codeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("reader listed the audit log: %v", err)
	}
}

// recordEvents records an installation event of each type, in order.
func recordEvents(t *testing.T, f *eventFixture, types ...string) {
	t.Helper()
	for _, kind := range types {
		if err := events.Observe(
			t.Context(),
			f.queries,
			events.Observation{Type: kind},
		); err != nil {
			t.Fatal(err)
		}
	}
}

func publishEvents(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if err := events.Publish(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
}

func (f *eventFixture) streamClient(t *testing.T, asSystem *atomic.Bool) adminv1connect.EventAdminServiceClient {
	t.Helper()
	systemScopes := []genDb.EntityScope{
		{EntityType: genDb.EntityTypeSystem, EntityID: uuid.Nil, Scope: genDb.ScopeAdmin},
	}
	return testAdminEventClient(t, f.adminEvents, scopeInjector(func() []genDb.EntityScope {
		if asSystem.Load() {
			return systemScopes
		}
		return nil
	}).Interceptor)
}

func testEventClient(
	t *testing.T,
	handler *EventServer,
	principal connect.ServerInterceptor,
) eventv1connect.EventServiceClient {
	t.Helper()
	server := testEventServer(t, principal)
	eventv1connect.RegisterEventServiceHandler(server, handler)
	return eventv1connect.NewEventServiceClient(connect.NewClient(connectinprocess.New(server)))
}

func testAdminEventClient(
	t *testing.T,
	handler *EventAdminServer,
	principal connect.ServerInterceptor,
) adminv1connect.EventAdminServiceClient {
	t.Helper()
	server := testEventServer(t, principal)
	adminv1connect.RegisterEventAdminServiceHandler(server, handler)
	return adminv1connect.NewEventAdminServiceClient(connect.NewClient(connectinprocess.New(server)))
}

func testEventServer(t *testing.T, principal connect.ServerInterceptor) *connect.Server {
	t.Helper()
	var handlers sync.WaitGroup
	t.Cleanup(handlers.Wait)
	server := connect.NewServer(func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			handlers.Add(1)
			defer handlers.Done()
			return next(ctx, spec, stream)
		}
	}, principal)
	return server
}

func TestStreamEventsRequiresSystemAndFollows(t *testing.T) {
	f := newEventFixture(t)
	f.adminEvents.poll = 10 * time.Millisecond
	var asSystem atomic.Bool
	asSystem.Store(true)
	client := f.streamClient(t, &asSystem)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	recordEvents(t, f, events.BuildCreated, events.BuildStarted)
	publishEvents(t, f.pool)
	stream, err := client.StreamEvents(ctx, &adminv1.StreamEventsRequest{})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	var initial []string
	for len(initial) < 2 {
		message, receiveErr := stream.Receive()
		if receiveErr != nil {
			t.Fatalf("initial events after %v: %v", initial, receiveErr)
		}
		initial = append(initial, eventTypes(message.GetEvents())...)
	}
	if want := []string{events.BuildCreated, events.BuildStarted}; !slices.Equal(initial, want) {
		t.Fatalf("initial events = %v, want %v", initial, want)
	}

	if recordErr := events.Observe(f.owner, f.queries, events.Observation{Type: events.BuildFailed}); recordErr != nil {
		t.Fatalf("record: %v", recordErr)
	}
	publishEvents(t, f.pool)
	streamMessage, receiveErr := stream.Receive()
	if receiveErr != nil {
		t.Fatalf("no follow-up batch: %v", receiveErr)
	}
	if got := eventTypes(streamMessage.GetEvents()); len(got) != 1 || got[0] != events.BuildFailed {
		t.Fatalf("follow-up batch = %v", got)
	}
	environmentID := uuid.New()
	for _, kind := range []string{events.ResourceDegraded, events.ResourceRecovered} {
		if recordErr := events.Observe(
			f.owner,
			f.queries,
			events.Observation{Type: kind, EnvironmentID: &environmentID},
		); recordErr != nil {
			t.Fatal(recordErr)
		}
		publishEvents(t, f.pool)
		runtimeBatch, batchErr := stream.Receive()
		if batchErr != nil {
			t.Fatal(batchErr)
		}
		if len(runtimeBatch.GetEvents()) != 1 || runtimeBatch.GetEvents()[0].GetType() != kind ||
			runtimeBatch.GetEvents()[0].GetEnvironmentId() != environmentID.String() {
			t.Fatalf("runtime batch = %v", runtimeBatch)
		}
	}
	cancel()

	asSystem.Store(false)
	denied, err := client.StreamEvents(t.Context(), &adminv1.StreamEventsRequest{})
	if err == nil {
		_, err = denied.Receive()
		if err == nil {
			t.Fatal("non-system caller received events")
		}
	}
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("non-system stream: %v", err)
	}
}

func TestStreamEventsDeliversLateCommitsAfterPublishedEvents(t *testing.T) {
	f := newEventFixture(t)
	f.adminEvents.poll = 10 * time.Millisecond
	var asSystem atomic.Bool
	asSystem.Store(true)
	client := f.streamClient(t, &asSystem)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	recordEvents(t, f, events.BuildCreated)
	open, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() {
		if rollbackErr := open.Rollback(
			context.Background(),
		); rollbackErr != nil &&
			!errors.Is(rollbackErr, pgx.ErrTxClosed) {
			t.Errorf("rollback: %v", rollbackErr)
		}
	}()
	if recordErr := events.Observe(
		ctx,
		genDb.New(open),
		events.Observation{Type: events.BuildFailed},
	); recordErr != nil {
		t.Fatalf("record in open transaction: %v", recordErr)
	}
	if recordErr := events.Observe(
		ctx,
		f.queries,
		events.Observation{Type: events.BuildStarted},
	); recordErr != nil {
		t.Fatalf("record committed: %v", recordErr)
	}

	publishEvents(t, f.pool)
	stream, err := client.StreamEvents(ctx, &adminv1.StreamEventsRequest{})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	var delivered []string
	var cursor string
	receiveUntil := func(n int) {
		t.Helper()
		for len(delivered) < n {
			next, receiveErr := stream.Receive()
			if receiveErr != nil {
				t.Fatalf("stream ended after %v: %v", delivered, receiveErr)
			}
			delivered = append(delivered, eventTypes(next.GetEvents())...)
			cursor = next.GetCursor()
		}
	}
	receiveUntil(2)
	if want := []string{
		events.BuildCreated,
		events.BuildStarted,
	}; !slices.Equal(
		delivered,
		want,
	) {
		t.Fatalf("delivered while a transaction was open = %v, want %v", delivered, want)
	}

	if commitErr := open.Commit(ctx); commitErr != nil {
		t.Fatalf("commit: %v", commitErr)
	}
	publishEvents(t, f.pool)
	want := []string{events.BuildCreated, events.BuildStarted, events.BuildFailed}
	receiveUntil(len(want))
	if !slices.Equal(delivered, want) {
		t.Fatalf("delivered %v, want %v", delivered, want)
	}
	cancel()

	if recordErr := events.Observe(
		t.Context(),
		f.queries,
		events.Observation{Type: events.ClusterSilent},
	); recordErr != nil {
		t.Fatalf("record after reconnect: %v", recordErr)
	}
	publishEvents(t, f.pool)
	resumeCtx, resumeCancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer resumeCancel()
	resumed, err := client.StreamEvents(resumeCtx, &adminv1.StreamEventsRequest{Cursor: cursor})
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	resumedMessage, receiveErr := resumed.Receive()
	if receiveErr != nil {
		t.Fatalf("no batch after resume: %v", receiveErr)
	}
	if got := eventTypes(resumedMessage.GetEvents()); !slices.Equal(got, []string{events.ClusterSilent}) {
		t.Fatalf("resumed batch = %v", got)
	}

	bad, err := client.StreamEvents(
		t.Context(),
		&adminv1.StreamEventsRequest{Cursor: "not-a-cursor"},
	)
	if err == nil {
		_, err = bad.Receive()
		if err == nil {
			t.Fatal("malformed cursor streamed events")
		}
	}
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("malformed cursor: %v", err)
	}
}

const failEventInsertsSQL = `
CREATE FUNCTION fail_event_insert() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'event store unavailable';
END;
$$ LANGUAGE plpgsql;
CREATE TRIGGER fail_event_insert BEFORE INSERT ON events FOR EACH ROW EXECUTE FUNCTION fail_event_insert();
CREATE TRIGGER fail_audit_insert BEFORE INSERT ON audit_log FOR EACH ROW EXECUTE FUNCTION fail_event_insert();
`

func TestMutationFailsWithoutItsEvent(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	orgs := NewOrgServer(f.pool, f.queries, InvitationConfig{}, limits.Defaults(), nil)
	orgID := uuid.MustParse(f.orgID)
	if _, err := f.pool.Exec(t.Context(), failEventInsertsSQL); err != nil {
		t.Fatalf("install failing trigger: %v", err)
	}

	_, err := orgs.UpdateOrg(f.owner, &orgv1.UpdateOrgRequest{OrgId: f.orgID, Name: new("renamed")})
	if err == nil {
		t.Fatal("update succeeded without its event")
	}
	org, err := f.queries.GetOrganizationByID(t.Context(), orgID)
	if err != nil || org.Name != "acme" {
		t.Fatalf("org after failed update = %q (%v)", org.Name, err)
	}

	_, err = orgs.DeleteOrg(f.owner, &orgv1.DeleteOrgRequest{OrgId: f.orgID})
	if err == nil {
		t.Fatal("delete succeeded without its event")
	}
	if _, getErr := f.queries.GetOrganizationByID(t.Context(), orgID); getErr != nil {
		t.Fatalf("org after failed delete: %v", getErr)
	}
}

type scopeInjector func() []genDb.EntityScope

func (s scopeInjector) Interceptor(next connect.ServerFunc) connect.ServerFunc {
	return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
		ctx = reqctx.WithPrincipal(ctx, reqctx.Principal{Scopes: s()})
		ctx = auth.WithStreamValidation(ctx, auth.StreamConfig{Interval: 10 * time.Millisecond, Timeout: time.Second},
			func(context.Context) (reqctx.Principal, error) { return reqctx.Principal{Scopes: s()}, nil })
		return next(ctx, spec, stream)
	}
}

func TestListEventsCapsTotalCount(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	if _, err := f.pool.Exec(t.Context(), `
INSERT INTO events (type, org_id, producer_type)
SELECT CASE WHEN g = 1 THEN 'build.failed' ELSE 'build.started' END, $1, 'api'
FROM generate_series(1, $2::int) g`, f.orgID, totalCountCap+5); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		filter *eventv1.EventFilter
		want   int32
	}{
		{nil, totalCountCap + 1},
		{&eventv1.EventFilter{Types: []string{events.BuildFailed}}, 1},
	} {
		got, err := f.events.ListEvents(f.owner, &eventv1.ListEventsRequest{
			OrgId: f.orgID, PageSize: 1, Filter: tc.filter, IncludeTotalCount: true,
		})
		if err != nil || got.GetTotalCount() != tc.want {
			t.Fatalf("filter %v total = %d (%v), want %d", tc.filter, got.GetTotalCount(), err, tc.want)
		}
	}
}

func TestListEventsRejectsAMalformedPageToken(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	_, err := f.events.ListEvents(f.owner, &eventv1.ListEventsRequest{OrgId: f.orgID, PageToken: "not a token"})
	if codeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("err = %v, want invalid argument", err)
	}
}

func recordActions(records []genDb.AuditLog) []string {
	out := make([]string, len(records))
	for i, r := range records {
		out[i] = r.Action
	}
	return out
}

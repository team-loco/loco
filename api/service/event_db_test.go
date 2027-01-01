package service

import (
	"context"
	"reflect"
	"slices"
	"sync"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	"github.com/team-loco/loco/api/tvm"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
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
	return &eventFixture{
		pool:        pool,
		queries:     queries,
		tenant:      tn,
		machine:     machine,
		events:      NewEventServer(pool, queries),
		adminEvents: NewEventAdminServer(pool, queries),
		audit:       NewAuditServer(pool, queries),
		adminAudit:  NewAuditAdminServer(NewAuditServer(pool, queries)),
		owner:       tn.owner(t),
		orgID:       tn.orgID.String(),
	}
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

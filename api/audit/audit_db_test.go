package audit_test

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"testing"

	"github.com/team-loco/loco/gen/go/loco/admin/v1/adminv1connect"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
	"github.com/team-loco/loco/gen/go/loco/org/v1/orgv1connect"
	"github.com/team-loco/loco/gen/go/loco/token/v1/tokenv1connect"
	"github.com/team-loco/loco/gen/go/loco/user/v1/userv1connect"
)

// cliSession is the session of the fixture user's requests.
var cliSession = uuid.MustParse("00000000-0000-4000-8000-0000000000c1")

const (
	orgName   = "acme"
	clientIP  = "203.0.113.9"
	userAgent = "loco-cli/1.2.3"
	requestID = "req-audit-1"
)

type fixture struct {
	pool    *pgxpool.Pool
	queries *genDb.Queries
	userID  uuid.UUID
	orgID   uuid.UUID
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	pool := dbtest.NewPool(t)
	q := genDb.New(pool)
	user, err := q.CreateUser(t.Context(), genDb.CreateUserParams{Email: "ada@example.test", Name: new("Ada")})
	if err != nil {
		t.Fatal(err)
	}
	org, err := q.CreateOrg(t.Context(), genDb.CreateOrgParams{Name: orgName, CreatedBy: new(user.ID)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(t.Context(),
		`INSERT INTO user_scopes (user_id, entity_type, entity_id, scope) VALUES ($1, 'organization', $2, 'admin')`,
		user.ID, org.ID); err != nil {
		t.Fatal(err)
	}
	return fixture{pool: pool, queries: q, userID: user.ID, orgID: org.ID}
}

// request is an RPC call to procedure from 203.0.113.9 by principal.
func request(ctx context.Context, procedure string, principal reqctx.Principal) context.Context {
	ctx = reqctx.WithRequest(ctx, reqctx.Request{
		ID: requestID, Procedure: procedure, ClientIP: netip.MustParseAddr(clientIP), UserAgent: userAgent,
	})
	return reqctx.WithPrincipal(ctx, principal)
}

func (f fixture) userRequest(ctx context.Context, procedure string) context.Context {
	return request(ctx, procedure, reqctx.Principal{
		Entity:    genDb.Entity{Type: genDb.EntityTypeUser, ID: f.userID},
		ActorType: genDb.DeploymentActorTypeUser, ActorID: f.userID, UserID: f.userID,
		SessionID: cliSession, Method: genDb.DeploymentMethodCli,
	})
}

// identity is who made a record, how they signed in and where from, for comparing records.
type identity struct {
	PrincipalType                  genDb.PrincipalType
	PrincipalID                    uuid.UUID
	PrincipalName, PrincipalEmail  string
	CredentialType                 genDb.CredentialType
	CredentialID                   uuid.UUID
	CredentialName                 string
	TokenOwnerType                 genDb.EntityType
	TokenOwnerID                   uuid.UUID
	Operator                       bool
	ClientIP, UserAgent, RequestID string
}

func identityOf(r audit.Entry) identity {
	deref := func(id *uuid.UUID) uuid.UUID {
		if id == nil {
			return uuid.Nil
		}
		return *id
	}
	out := identity{
		PrincipalType: r.PrincipalType, PrincipalID: deref(r.PrincipalID), PrincipalName: r.PrincipalName,
		PrincipalEmail: r.PrincipalEmail, CredentialType: r.CredentialType, CredentialID: deref(r.CredentialID),
		CredentialName: r.CredentialName, TokenOwnerID: deref(r.TokenOwnerID), Operator: r.ActedAsOperator,
		UserAgent: r.UserAgent,
	}
	if r.TokenOwnerType != nil {
		out.TokenOwnerType = *r.TokenOwnerType
	}
	if r.ClientIp != nil {
		out.ClientIP = r.ClientIp.String()
	}
	if r.RequestID != nil {
		out.RequestID = *r.RequestID
	}
	return out
}

func (f fixture) records(t *testing.T) []audit.Entry {
	t.Helper()
	rows, err := audit.List(t.Context(), genDb.New(f.pool), audit.Query{OrgID: f.orgID, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func (f fixture) updateOrg() audit.Action {
	return audit.Action{
		Name: audit.OrgUpdated, OrgID: &f.orgID,
		Target:  audit.Target{Type: events.SubjectOrg, ID: &f.orgID, Name: orgName},
		Changes: map[string]audit.Change{"name": {Before: orgName, After: "acme2"}},
	}
}

func TestRecordSnapshotsTheUserAndTheRequest(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.userRequest(t.Context(), orgv1connect.OrgServiceUpdateOrgProcedure)
	if err := audit.Record(ctx, f.queries, f.updateOrg()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `UPDATE users SET name = 'Renamed', email = 'new@example.test' WHERE id = $1`,
		f.userID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `DELETE FROM user_scopes WHERE user_id = $1`, f.userID); err != nil {
		t.Fatal(err)
	}
	if err := f.queries.DeleteUser(t.Context(), f.userID); err != nil {
		t.Fatal(err)
	}
	rows := f.records(t)
	if len(rows) != 1 {
		t.Fatalf("records = %d, want 1", len(rows))
	}
	r := rows[0]
	want := identity{
		PrincipalType: genDb.PrincipalTypeUser, PrincipalID: f.userID, PrincipalName: "Ada",
		PrincipalEmail: "ada@example.test", CredentialType: genDb.CredentialTypeCliSession, CredentialID: cliSession,
		ClientIP: clientIP, UserAgent: userAgent, RequestID: requestID,
	}
	if got := identityOf(r); got != want {
		t.Fatalf("identity = %+v, want the member as recorded %+v", got, want)
	}
	succeeded := r.Outcome == genDb.AuditOutcomeSucceeded
	if !succeeded || r.TargetName != orgName {
		t.Fatalf("outcome %s, target %q, want succeeded on %s", r.Outcome, r.TargetName, orgName)
	}
	if string(r.Changes) == "{}" {
		t.Fatalf("changes = %s, want the name change", r.Changes)
	}
}

func TestRecordNamesTheTokenNotItsCreator(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	var tokenID uuid.UUID
	if err := f.pool.QueryRow(
		t.Context(),
		`INSERT INTO api_tokens (display_suffix, token_hash, name, entity_type, entity_id, scopes, created_by, expires_at)
		 VALUES ('abcd', 'hash', 'ci', 'organization', $1, '[]', $2, NOW() + INTERVAL '1 day') RETURNING id`,
		f.orgID,
		f.userID,
	).Scan(&tokenID); err != nil {
		t.Fatal(err)
	}
	ctx := request(t.Context(), tokenv1connect.TokenServiceRevokeTokenProcedure, reqctx.Principal{
		Entity:    genDb.Entity{Type: genDb.EntityTypeOrganization, ID: f.orgID},
		ActorType: genDb.DeploymentActorTypeApiToken, ActorID: tokenID, Method: genDb.DeploymentMethodApiToken,
	})
	if err := audit.Record(ctx, f.queries, audit.Action{
		Name: audit.TokenRevoked, OrgID: &f.orgID, Target: audit.Target{Type: events.SubjectToken, Name: "other"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `DELETE FROM api_tokens WHERE id = $1`, tokenID); err != nil {
		t.Fatal(err)
	}
	want := identity{
		PrincipalType: genDb.PrincipalTypeApiToken, PrincipalID: tokenID, PrincipalName: "ci",
		CredentialType: genDb.CredentialTypeApiToken, CredentialID: tokenID, CredentialName: "ci",
		TokenOwnerType: genDb.EntityTypeOrganization, TokenOwnerID: f.orgID,
		ClientIP: clientIP, UserAgent: userAgent, RequestID: requestID,
	}
	if got := identityOf(f.records(t)[0]); got != want {
		t.Fatalf("identity = %+v, want the token ci and its owner %+v", got, want)
	}
}

func TestRecordMarksAnInstallationOperator(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	operator, err := f.queries.CreateUser(t.Context(), genDb.CreateUserParams{Email: "ops@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := request(t.Context(), orgv1connect.OrgServiceUpdateOrgProcedure, reqctx.Principal{
		Entity:    genDb.Entity{Type: genDb.EntityTypeUser, ID: operator.ID},
		ActorType: genDb.DeploymentActorTypeUser, ActorID: operator.ID, UserID: operator.ID,
		Method: genDb.DeploymentMethodWeb,
	})
	reqctx.MarkOperatorAuthority(ctx)
	if err = audit.Record(ctx, f.queries, f.updateOrg()); err != nil {
		t.Fatal(err)
	}
	got := identityOf(f.records(t)[0])
	if !got.Operator {
		t.Fatalf("identity = %+v, want marked as an operator's", got)
	}
	if got.CredentialType != genDb.CredentialTypeSession {
		t.Fatalf("credential = %s, want a web session", got.CredentialType)
	}
}

func TestRecordKeepsAnActionTheProcedureDoesNotDeclare(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.userRequest(t.Context(), orgv1connect.OrgServiceGetOrgProcedure)
	if err := audit.Record(ctx, f.queries, f.updateOrg()); err != nil {
		t.Fatalf("record an undeclared action: %v", err)
	}
	if rows := f.records(t); len(rows) != 1 {
		t.Fatalf("records = %d, want the undeclared action recorded", len(rows))
	}
}

func TestRecordSystemHasNoCredentialOrOrigin(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.userRequest(t.Context(), orgv1connect.OrgServiceUpdateOrgProcedure)
	if err := audit.RecordSystem(ctx, f.queries, audit.Action{
		Name: audit.BuildHistoryPruned, OrgID: &f.orgID, Data: map[string]any{events.FieldDeleted: 3},
	}); err != nil {
		t.Fatal(err)
	}
	want := identity{
		PrincipalType: genDb.PrincipalTypeSystem, CredentialType: genDb.CredentialTypeNone, RequestID: requestID,
	}
	if got := identityOf(f.records(t)[0]); got != want {
		t.Fatalf("identity = %+v, want principal system without credential or origin %+v", got, want)
	}
}

func TestRecordRollsBackWithItsChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.userRequest(t.Context(), orgv1connect.OrgServiceUpdateOrgProcedure)
	errChange := errors.New("the change failed")
	err := pgx.BeginFunc(t.Context(), f.pool, func(tx pgx.Tx) error {
		if err := audit.Record(ctx, genDb.New(tx), f.updateOrg()); err != nil {
			return err
		}
		return errChange
	})
	if !errors.Is(err, errChange) {
		t.Fatalf("transaction = %v", err)
	}
	if rows := f.records(t); len(rows) != 0 {
		t.Fatalf("records after rollback = %d, want none", len(rows))
	}
}

func TestRecordsAreAppendOnly(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.userRequest(t.Context(), orgv1connect.OrgServiceUpdateOrgProcedure)
	if err := audit.Record(ctx, f.queries, f.updateOrg()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `UPDATE audit_log SET principal_name = 'forged'`); err == nil {
		t.Fatal("updated an audit record")
	}
	if _, err := f.pool.Exec(t.Context(), `DELETE FROM audit_log`); err == nil {
		t.Fatal("deleted an audit record outside retention")
	}
	if err := events.Publish(t.Context(), f.pool); err != nil {
		t.Fatalf("publishing a record: %v", err)
	}
	err := pgx.BeginFunc(t.Context(), f.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `SET LOCAL loco.audit_retention = 'on'`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `DELETE FROM audit_log`)
		return err
	})
	if err != nil {
		t.Fatalf("retention delete: %v", err)
	}
}

func TestEventsAndRecordsShareOneStream(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.userRequest(t.Context(), orgv1connect.OrgServiceUpdateOrgProcedure)
	if err := events.Observe(
		ctx,
		f.queries,
		events.Observation{Type: events.BuildStarted, OrgID: &f.orgID},
	); err != nil {
		t.Fatal(err)
	}
	if err := audit.Record(ctx, f.queries, f.updateOrg()); err != nil {
		t.Fatal(err)
	}
	if err := events.Observe(
		ctx,
		f.queries,
		events.Observation{Type: events.BuildFailed, OrgID: &f.orgID},
	); err != nil {
		t.Fatal(err)
	}
	if err := events.Publish(t.Context(), f.pool); err != nil {
		t.Fatal(err)
	}
	rows, err := f.pool.Query(t.Context(), `
		SELECT type, stream_position FROM events UNION ALL SELECT action, stream_position FROM audit_log
		ORDER BY 2`)
	if err != nil {
		t.Fatal(err)
	}
	type published struct {
		Kind     string
		Position int64
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[published])
	if err != nil {
		t.Fatal(err)
	}
	want := []published{{events.BuildStarted, 1}, {audit.OrgUpdated, 2}, {events.BuildFailed, 3}}
	if len(got) != len(want) {
		t.Fatalf("published = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("published = %v, want %v", got, want)
		}
	}
	position, err := f.queries.GetEventStreamPosition(t.Context())
	if err != nil || position != 3 {
		t.Fatalf("stream position = %d (%v), want 3", position, err)
	}
}

// refusal is the error a check of required against no grants returns.
func (f fixture) refusal(t *testing.T, required genDb.EntityScope) error {
	t.Helper()
	err := authz.New(f.queries).Check(t.Context(), nil, required)
	if err == nil {
		t.Fatal("a check without grants passed")
	}
	return connect.NewError(connect.CodePermissionDenied, "permission denied").WithCause(err)
}

func (f fixture) orgWrite() genDb.EntityScope {
	return genDb.EntityScope{EntityType: genDb.EntityTypeOrganization, EntityID: f.orgID, Scope: genDb.ScopeWrite}
}

func (f fixture) deniedCount(t *testing.T) (records, attempts int) {
	t.Helper()
	if err := f.pool.QueryRow(t.Context(),
		`SELECT count(*), COALESCE(sum(repeat_count), 0) FROM audit_log WHERE outcome = 'denied'`,
	).Scan(&records, &attempts); err != nil {
		t.Fatal(err)
	}
	return records, attempts
}

func TestDeniedRecordsOnlyCountRepeats(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.userRequest(t.Context(), orgv1connect.OrgServiceUpdateOrgProcedure)
	if err := audit.RecordDenied(ctx, f.pool, f.refusal(t, f.orgWrite())); err != nil {
		t.Fatal(err)
	}
	if err := audit.Record(ctx, f.queries, f.updateOrg()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(),
		`UPDATE audit_log SET repeat_count = repeat_count + 1 WHERE outcome = 'denied'`); err != nil {
		t.Fatalf("counting a repeat: %v", err)
	}
	for name, update := range map[string]string{
		"succeeded record": `UPDATE audit_log SET repeat_count = repeat_count + 1 WHERE outcome = 'succeeded'`,
		"other field": `UPDATE audit_log SET repeat_count = repeat_count + 1, outcome_reason = 'x'
WHERE outcome = 'denied'`,
		"more than one":     `UPDATE audit_log SET repeat_count = repeat_count + 2 WHERE outcome = 'denied'`,
		"decrementing back": `UPDATE audit_log SET repeat_count = repeat_count - 1 WHERE outcome = 'denied'`,
	} {
		if _, err := f.pool.Exec(t.Context(), update); err == nil {
			t.Errorf("%s: update was allowed", name)
		}
	}
	var reason, target string
	var repeats int
	if err := f.pool.QueryRow(
		t.Context(),
		`SELECT outcome_reason, target_name, repeat_count FROM audit_log WHERE outcome = 'denied'`,
	).Scan(&reason, &target, &repeats); err != nil {
		t.Fatal(err)
	}
	if reason != "requires organization:write" {
		t.Errorf("denied reason = %q, want requires organization:write", reason)
	}
	if target != orgName {
		t.Errorf("denied target name = %q, want %q", target, orgName)
	}
	if repeats != 2 {
		t.Errorf("denied repeats = %d, want 2", repeats)
	}
}

func TestDeniedRecordOutlivesTheRequest(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx, cancel := context.WithCancel(f.userRequest(t.Context(), orgv1connect.OrgServiceUpdateOrgProcedure))
	cancel()
	if err := audit.RecordDenied(ctx, f.pool, f.refusal(t, f.orgWrite())); err != nil {
		t.Fatal(err)
	}
	if records, _ := f.deniedCount(t); records != 1 {
		t.Fatalf("denied records after the request ended = %d, want 1", records)
	}
}

func TestConcurrentFirstDenialsFoldIntoOneRecord(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.userRequest(t.Context(), orgv1connect.OrgServiceUpdateOrgProcedure)
	refused := f.refusal(t, f.orgWrite())
	const attempts = 16
	start := make(chan struct{})
	errs := make(chan error, attempts)
	var wg sync.WaitGroup
	for range attempts {
		wg.Go(func() {
			<-start
			errs <- audit.RecordDenied(ctx, f.pool, refused)
		})
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	records, counted := f.deniedCount(t)
	if records != 1 {
		t.Errorf("denied records = %d, want 1", records)
	}
	if counted != attempts {
		t.Errorf("denied attempts = %d, want %d", counted, attempts)
	}
}

func TestDeniedRecordMarksNoOperator(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	outsider, err := f.queries.CreateUser(t.Context(), genDb.CreateUserParams{Email: "eve@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := request(t.Context(), orgv1connect.OrgServiceUpdateOrgProcedure, reqctx.Principal{
		Entity:    genDb.Entity{Type: genDb.EntityTypeUser, ID: outsider.ID},
		ActorType: genDb.DeploymentActorTypeUser, ActorID: outsider.ID, UserID: outsider.ID,
		SessionID: uuid.New(), Method: genDb.DeploymentMethodWeb,
	})
	if err = audit.RecordDenied(ctx, f.pool, f.refusal(t, f.orgWrite())); err != nil {
		t.Fatal(err)
	}
	var operator bool
	if err = f.pool.QueryRow(t.Context(),
		`SELECT acted_as_operator FROM audit_log WHERE outcome = 'denied'`).Scan(&operator); err != nil {
		t.Fatal(err)
	}
	if operator {
		t.Fatal("a refused outsider is marked as an installation operator")
	}
}

func TestDeniedRecordNamesTheAction(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		procedure string
		// action is the recorded action; empty when nothing is recorded.
		action string
	}{
		"one declared action": {orgv1connect.OrgServiceUpdateOrgProcedure, audit.OrgUpdated},
		"several declared": {
			adminv1connect.UserAdminServiceSetUserStatusProcedure,
			"loco.admin.v1.UserAdminService/SetUserStatus",
		},
		"declared read":   {orgv1connect.OrgServiceListUserOrgsProcedure, ""},
		"undeclared read": {orgv1connect.OrgServiceGetOrgProcedure, ""},
		"not audited":     {userv1connect.UserServiceLogoutProcedure, ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			ctx := f.userRequest(t.Context(), tc.procedure)
			if err := audit.RecordDenied(ctx, f.pool, f.refusal(t, f.orgWrite())); err != nil {
				t.Fatal(err)
			}
			rows, err := f.pool.Query(t.Context(), `SELECT action FROM audit_log WHERE outcome = 'denied'`)
			if err != nil {
				t.Fatal(err)
			}
			actions, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			if tc.action != "" {
				want = []string{tc.action}
			}
			if !slices.Equal(actions, want) {
				t.Fatalf("denied actions = %v, want %v", actions, want)
			}
		})
	}
}

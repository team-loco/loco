package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/auth"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	tokenv1 "github.com/team-loco/loco/gen/go/loco/token/v1"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
	"github.com/team-loco/loco/internal/rpc"
)

// elevate gives the principal of ctx an hour's elevation whose reaches nothing records, for tests
// of what an elevated operator may do. TestElevationGatesAndAuditsOperatorReach covers the recording.
func elevate(ctx context.Context) context.Context {
	p, _ := reqctx.PrincipalFrom(ctx)
	p.Elevation = &reqctx.Elevation{ID: uuid.New(), Reason: "test", EndsAt: time.Now().Add(time.Hour)}
	ctx = reqctx.WithReachRecorder(ctx, func(context.Context, uuid.UUID) error { return nil })
	return reqctx.WithPrincipal(ctx, p)
}

// elevateUser starts an hour's elevation for user through the API.
func elevateUser(t *testing.T, user membershipUser) {
	t.Helper()
	if _, err := user.clients.SystemRole.StartSystemElevation(t.Context(), &adminv1.StartSystemElevationRequest{
		Reason: "test",
	}); err != nil {
		t.Fatalf("elevate %s: %v", user.subject, err)
	}
}

func elevationRequired(err error) bool {
	info, ok := rpc.ErrorDetail[*errdetails.ErrorInfo](err)
	return connect.CodeOf(err) == connect.CodePermissionDenied && ok &&
		info.GetReason() == elevationRequiredReason && info.GetDomain() == elevationErrorDomain
}

// operatorAccesses counts the organization's records of an operator's first reach, with their reasons.
func operatorAccesses(t *testing.T, a *membershipAPI, orgID string) []string {
	t.Helper()
	rows, err := a.pool.Query(t.Context(), `
SELECT data->>'reason' FROM audit_log
WHERE org_id = $1 AND action = $2 AND acted_as_operator AND principal_type = 'user'
ORDER BY seq`, orgID, audit.OrgOperatorAccessed)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var reasons []string
	for rows.Next() {
		var reason string
		if err := rows.Scan(&reason); err != nil {
			t.Fatal(err)
		}
		reasons = append(reasons, reason)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return reasons
}

func TestElevationGatesAndAuditsOperatorReach(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	operator := o.api.signUp(t, "operator")
	roles := auth.SystemRoles{Readers: []string{membershipEmail("operator")}}
	if err := auth.SyncSystemRoles(t.Context(), o.api.pool, roles); err != nil {
		t.Fatal(err)
	}
	o.api.resolver = auth.NewResolver(o.api.pool, auth.SignupPolicy{}, limits.Defaults(), time.Hour,
		auth.WithSystemRoles(roles))
	o.api.signIn(t, "operator")
	ctx := t.Context()
	readOrg := func() error {
		_, err := operator.clients.Org.GetOrg(ctx, &orgv1.GetOrgRequest{OrgId: o.orgID})
		if err != nil {
			return err
		}
		_, err = operator.clients.Workspace.GetWorkspace(ctx, &workspacev1.GetWorkspaceRequest{WorkspaceId: o.shared})
		return err
	}

	if err := readOrg(); !elevationRequired(err) {
		t.Fatalf("read before elevating = %v, want an elevation-required refusal", err)
	}
	if _, err := operator.clients.SystemRole.ListSystemRoles(ctx, &adminv1.ListSystemRolesRequest{}); err != nil {
		t.Fatalf("an installation read needed an elevation: %v", err)
	}
	if got, err := operator.clients.SystemRole.GetSystemElevation(ctx, &adminv1.GetSystemElevationRequest{}); err != nil ||
		got.GetElevation() != nil {
		t.Fatalf("elevation before starting one = %v, %v", got, err)
	}

	started, err := operator.clients.SystemRole.StartSystemElevation(ctx, &adminv1.StartSystemElevationRequest{
		Reason: "incident 42", Duration: durationpb.New(30 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if left := time.Until(started.GetElevation().GetEndsAt().AsTime()); left < 29*time.Minute || left > 30*time.Minute {
		t.Errorf("elevation ends in %v, want 30m", left)
	}
	_, err = operator.clients.SystemRole.StartSystemElevation(ctx, &adminv1.StartSystemElevationRequest{Reason: "again"})
	if connect.CodeOf(err) != connect.CodeAlreadyExists {
		t.Errorf("second elevation = %v, want AlreadyExists", err)
	}
	for range 3 {
		if err := readOrg(); err != nil {
			t.Fatalf("elevated read: %v", err)
		}
	}
	if _, err := o.owner.clients.Org.GetOrg(ctx, &orgv1.GetOrgRequest{OrgId: o.orgID}); err != nil {
		t.Fatal(err)
	}
	if got := operatorAccesses(t, o.api, o.orgID); len(got) != 1 || got[0] != "incident 42" {
		t.Fatalf("operator accesses after one elevation = %v, want one with its reason", got)
	}

	if _, err := operator.clients.SystemRole.EndSystemElevation(ctx, &adminv1.EndSystemElevationRequest{}); err != nil {
		t.Fatal(err)
	}
	if err := readOrg(); !elevationRequired(err) {
		t.Fatalf("read after ending the elevation = %v, want an elevation-required refusal", err)
	}
	_, err = operator.clients.SystemRole.EndSystemElevation(ctx, &adminv1.EndSystemElevationRequest{})
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("ending no elevation = %v, want NotFound", err)
	}

	elevateUser(t, operator)
	if err := readOrg(); err != nil {
		t.Fatalf("read in a new elevation: %v", err)
	}
	if got := operatorAccesses(t, o.api, o.orgID); len(got) != 2 {
		t.Fatalf("operator accesses after two elevations = %v, want one per elevation", got)
	}
	var startedCount, ended int
	if err := o.api.pool.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE action = $2), count(*) FILTER (WHERE action = $3)
FROM audit_log WHERE principal_id = $1 AND org_id IS NULL`,
		operator.id, audit.SystemElevationStarted, audit.SystemElevationEnded).Scan(&startedCount, &ended); err != nil {
		t.Fatal(err)
	}
	if startedCount != 2 || ended != 1 {
		t.Errorf("installation log has %d elevations started and %d ended, want 2 and 1", startedCount, ended)
	}
}

func TestAPITokenCannotElevateOrReachAnOrganization(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	operator := o.api.signUp(t, "operator")
	if err := o.api.queries.AddUserScope(t.Context(), genDb.AddUserScopeParams{
		UserID: operator.id, EntityType: genDb.EntityTypeSystem, EntityID: uuid.Nil, Scope: genDb.ScopeAdmin,
	}); err != nil {
		t.Fatal(err)
	}
	elevateUser(t, operator)
	issued, err := operator.clients.Token.CreateToken(t.Context(), &tokenv1.CreateTokenRequest{
		Name: "operator", EntityType: tokenv1.EntityType_ENTITY_TYPE_USER, EntityId: operator.id.String(),
		ExpiresInSec: 3600,
		Scopes: []*tokenv1.EntityScope{{
			EntityType: tokenv1.EntityType_ENTITY_TYPE_SYSTEM, EntityId: uuid.Nil.String(), Scope: tokenv1.Scope_SCOPE_ADMIN,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	token := rpc.NewHTTPClients(http.DefaultClient, o.api.url, issued.GetToken())
	if _, err := token.Org.GetOrg(t.Context(), &orgv1.GetOrgRequest{OrgId: o.orgID}); !elevationRequired(err) {
		t.Errorf("token read while its owner is elevated = %v, want an elevation-required refusal", err)
	}
	_, err = token.SystemRole.StartSystemElevation(t.Context(), &adminv1.StartSystemElevationRequest{Reason: "token"})
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("token elevation = %v, want PermissionDenied", err)
	}
}

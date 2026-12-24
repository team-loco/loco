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
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/auth"
	"github.com/team-loco/loco/api/elevation"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"
	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	tokenv1 "github.com/team-loco/loco/gen/go/loco/token/v1"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
	"github.com/team-loco/loco/internal/rpc"
)

// elevate gives the principal of ctx an hour's elevation whose reaches nothing records, for tests
// of what an elevated operator may do. TestElevationGatesAndAuditsOperatorReach covers the recording.
func elevate(ctx context.Context) context.Context {
	p, _ := reqctx.PrincipalFrom(ctx)
	p.Elevation = &reqctx.Elevation{ID: uuid.New(), Reason: "test elevation", EndsAt: time.Now().Add(time.Hour)}
	ctx = reqctx.WithReachRecorder(ctx, func(context.Context, uuid.UUID) error { return nil })
	return reqctx.WithPrincipal(ctx, p)
}

// elevateUser starts an hour's elevation for user through the API.
func elevateUser(t *testing.T, user membershipUser) {
	t.Helper()
	if _, err := user.clients.SystemRole.StartSystemElevation(t.Context(), &adminv1.StartSystemElevationRequest{
		Reason: "test elevation",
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
	current, err := operator.clients.SystemRole.GetSystemElevation(ctx, &adminv1.GetSystemElevationRequest{})
	if err != nil || current.GetElevation() != nil {
		t.Fatalf("elevation before starting one = %v, %v", current, err)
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
	_, err = operator.clients.SystemRole.StartSystemElevation(
		ctx,
		&adminv1.StartSystemElevationRequest{Reason: "again"},
	)
	if connect.CodeOf(err) != connect.CodeAlreadyExists {
		t.Errorf("second elevation = %v, want AlreadyExists", err)
	}
	for range 3 {
		if readErr := readOrg(); readErr != nil {
			t.Fatalf("elevated read: %v", readErr)
		}
	}
	if _, err = o.owner.clients.Org.GetOrg(ctx, &orgv1.GetOrgRequest{OrgId: o.orgID}); err != nil {
		t.Fatal(err)
	}
	if got := operatorAccesses(t, o.api, o.orgID); len(got) != 1 || got[0] != "incident 42" {
		t.Fatalf("operator accesses after one elevation = %v, want one with its reason", got)
	}

	if _, err = operator.clients.SystemRole.EndSystemElevation(ctx, &adminv1.EndSystemElevationRequest{}); err != nil {
		t.Fatal(err)
	}
	if err = readOrg(); !elevationRequired(err) {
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
		Scopes: []*tokenv1.EntityScope{
			{
				EntityType: tokenv1.EntityType_ENTITY_TYPE_SYSTEM,
				EntityId:   uuid.Nil.String(),
				Scope:      tokenv1.Scope_SCOPE_ADMIN,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	token := rpc.NewHTTPClients(http.DefaultClient, o.api.url, issued.GetToken())
	if _, err = token.Org.GetOrg(t.Context(), &orgv1.GetOrgRequest{OrgId: o.orgID}); !elevationRequired(err) {
		t.Errorf("token read while its owner is elevated = %v, want an elevation-required refusal", err)
	}
	_, err = token.SystemRole.StartSystemElevation(t.Context(), &adminv1.StartSystemElevationRequest{Reason: "token"})
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("token elevation = %v, want PermissionDenied", err)
	}
}

func TestElevationRefusesShortDurationsAndBlankReasons(t *testing.T) {
	t.Parallel()
	a, admin := newSystemRoleAPI(t)
	for name, req := range map[string]*adminv1.StartSystemElevationRequest{
		"half a second": {Reason: "incident 7", Duration: durationpb.New(500 * time.Millisecond)},
		"59 seconds":    {Reason: "incident 7", Duration: durationpb.New(59 * time.Second)},
		"blank reason":  {Reason: " \t\n "},
	} {
		_, err := admin.clients.SystemRole.StartSystemElevation(t.Context(), req)
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: got %v, want InvalidArgument", name, err)
		}
	}
	if _, err := a.queries.GetActiveSystemElevation(t.Context(), admin.id); err == nil {
		t.Error("a refused request started an elevation")
	}
}

func TestRevokingASystemRoleEndsItsElevation(t *testing.T) {
	t.Parallel()
	a, admin := newSystemRoleAPI(t)
	operator := a.signUp(t, "operator")
	if _, err := admin.clients.SystemRole.GrantSystemRole(t.Context(), &adminv1.GrantSystemRoleRequest{
		UserId: operator.id.String(), Role: roleRead,
	}); err != nil {
		t.Fatal(err)
	}
	elevateUser(t, operator)
	if _, err := admin.clients.SystemRole.RevokeSystemRole(t.Context(), &adminv1.RevokeSystemRoleRequest{
		UserId: operator.id.String(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.queries.GetActiveSystemElevation(t.Context(), operator.id); err == nil {
		t.Error("the elevation outlived the revoked role")
	}
	var ended int
	if err := a.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM audit_log WHERE action = $1 AND target_id = $2`,
		audit.SystemElevationEnded, operator.id).Scan(&ended); err != nil {
		t.Fatal(err)
	}
	if ended != 1 {
		t.Errorf("installation log has %d elevations ended, want 1", ended)
	}
}

func TestElevationDoesNotReachAPITokens(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	operator := o.api.signUp(t, "operator")
	if err := o.api.queries.AddUserScope(t.Context(), genDb.AddUserScopeParams{
		UserID: operator.id, EntityType: genDb.EntityTypeSystem, EntityID: uuid.Nil, Scope: genDb.ScopeAdmin,
	}); err != nil {
		t.Fatal(err)
	}
	elevateUser(t, operator)
	orgRead := []*tokenv1.EntityScope{{
		EntityType: tokenv1.EntityType_ENTITY_TYPE_ORGANIZATION, EntityId: o.orgID, Scope: tokenv1.Scope_SCOPE_READ,
	}}
	for name, req := range map[string]*tokenv1.CreateTokenRequest{
		"own token with an organization's scope": {
			Name: "own", EntityType: tokenv1.EntityType_ENTITY_TYPE_USER, EntityId: operator.id.String(),
			ExpiresInSec: 3600, Scopes: orgRead,
		},
		"organization's token": {
			Name: "org", EntityType: tokenv1.EntityType_ENTITY_TYPE_ORGANIZATION, EntityId: o.orgID,
			ExpiresInSec: 3600, Scopes: orgRead,
		},
	} {
		_, err := operator.clients.Token.CreateToken(t.Context(), req)
		if connect.CodeOf(err) != connect.CodePermissionDenied || elevationRequired(err) {
			t.Errorf("%s: got %v, want a PermissionDenied that offers no elevation", name, err)
		}
	}
}

func TestReachRecordsWhileTheRequestLocksTheOrganization(t *testing.T) {
	t.Parallel()
	o := newMembershipOrg(t)
	operator := o.api.signUp(t, "operator")
	if err := o.api.queries.AddUserScope(t.Context(), genDb.AddUserScopeParams{
		UserID: operator.id, EntityType: genDb.EntityTypeSystem, EntityID: uuid.Nil, Scope: genDb.ScopeRead,
	}); err != nil {
		t.Fatal(err)
	}
	elevateUser(t, operator)
	active, err := o.api.queries.GetActiveSystemElevation(t.Context(), operator.id)
	if err != nil {
		t.Fatal(err)
	}
	orgID := uuid.MustParse(o.orgID)
	tx, err := o.api.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := genDb.New(tx).LockOrgForMembership(t.Context(), orgID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ctx = reqctx.WithPrincipal(ctx, reqctx.Principal{
		UserID: operator.id, Elevation: &reqctx.Elevation{ID: active.ID, Reason: active.Reason, EndsAt: active.EndsAt},
	})
	if err := elevation.NewRecorder(o.api.pool)(ctx, orgID); err != nil {
		t.Fatalf("record a reach while the organization is locked: %v", err)
	}
}

func TestActivityListingsAskAnUnelevatedOperatorToElevate(t *testing.T) {
	t.Parallel()
	f := newJobFixture(t, "*/5 * * * *")
	var workspaceID uuid.UUID
	if err := f.pool.QueryRow(t.Context(), `SELECT workspace_id FROM resources WHERE id = $1`, f.resourceID).
		Scan(&workspaceID); err != nil {
		t.Fatal(err)
	}
	systemRead := genDb.EntityScope{EntityType: genDb.EntityTypeSystem, Scope: genDb.ScopeRead}
	resourceRead := genDb.EntityScope{
		EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeRead,
	}
	start, end := timestamppb.New(time.Now().Add(-time.Hour)), timestamppb.Now()
	listings := func(scopes ...genDb.EntityScope) map[string]error {
		ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{Scopes: scopes})
		_, listErr := f.deploymentServer().ListDeployments(ctx, &deploymentv1.ListDeploymentsRequest{
			WorkspaceId: workspaceID.String(), EnvironmentId: f.envID.String(),
		})
		_, bucketsErr := f.deploymentServer().QueryDeploymentBuckets(ctx, &deploymentv1.QueryDeploymentBucketsRequest{
			WorkspaceId: workspaceID.String(), EnvironmentId: f.envID.String(),
			StartTime: start, EndTime: end, BucketCount: 4,
		})
		_, jobsErr := f.resources.QueryJobActivity(ctx, &resourcev1.QueryJobActivityRequest{
			EnvironmentId: f.envID.String(), StartTime: start, EndTime: end, BucketCount: 4,
		})
		builds := NewBuildServer(f.pool, f.queries, nil, BuildConfig{}, limits.Defaults(), GitHubBuilds{})
		_, buildsErr := builds.ListBuilds(ctx, &buildv1.ListBuildsRequest{
			WorkspaceId: workspaceID.String(), OriginEnvironmentId: new(f.envID.String()),
		})
		return map[string]error{
			"ListDeployments": listErr, "QueryDeploymentBuckets": bucketsErr, "QueryJobActivity": jobsErr,
			"ListBuilds": buildsErr,
		}
	}
	for name, err := range listings(systemRead) {
		if !elevationRequired(err) {
			t.Errorf("%s without an elevation: %v, want a refusal that asks for one", name, err)
		}
	}
	// An operator's own grant on one of the workspace's resources still lists what it covers.
	for name, err := range listings(systemRead, resourceRead) {
		if err != nil {
			t.Errorf("%s with a grant in the workspace: %v", name, err)
		}
	}
}

package interceptor

import (
	"net/http"
	"net/netip"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/team-loco/loco/api/auth"
	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
	"github.com/team-loco/loco/api/tvm"
	"github.com/team-loco/loco/gen/go/loco/org/v1/orgv1connect"
)

type authFixture struct {
	interceptor *authInterceptor
	machine     *tvm.VendingMachine
	queries     *genDb.Queries
	user        genDb.User
}

func newAuthFixture(t *testing.T) *authFixture {
	t.Helper()
	queries := genDb.New(dbtest.NewPool(t))
	machine := tvm.NewVendingMachine(queries, tvm.Config{
		MaxAPITokenDuration:         time.Hour,
		SessionAccessTokenDuration:  time.Hour,
		SessionRefreshTokenDuration: time.Hour,
		LastUsedUpdateInterval:      time.Minute,
	})
	user, err := queries.CreateUser(t.Context(), genDb.CreateUserParams{Email: "dev@example.test"})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	return &authFixture{
		interceptor: NewAuthInterceptor(machine, auth.StreamConfig{Interval: time.Minute, Timeout: time.Second}),
		machine:     machine,
		queries:     queries,
		user:        user,
	}
}

func withBearer(token string) http.Header {
	h := http.Header{}
	h.Set("Authorization", "Bearer "+token)
	return h
}

func TestAuthenticateRejectsSuspendedUsers(t *testing.T) {
	t.Parallel()
	f := newAuthFixture(t)
	user := f.user
	org, err := f.queries.CreateOrg(t.Context(), genDb.CreateOrgParams{Name: "acme", CreatedBy: new(user.ID)})
	if err != nil {
		t.Fatalf("create org: %v", err)
	}
	orgScope := genDb.EntityScope{EntityType: genDb.EntityTypeOrganization, EntityID: org.ID, Scope: genDb.ScopeRead}
	if scopeErr := f.queries.AddUserScope(t.Context(), genDb.AddUserScopeParams{
		UserID: user.ID, EntityType: orgScope.EntityType, EntityID: orgScope.EntityID, Scope: orgScope.Scope,
	}); scopeErr != nil {
		t.Fatalf("grant org scope: %v", scopeErr)
	}
	sessionToken, _, err := f.machine.IssueSession(t.Context(), user.ID, netip.Addr{}, "")
	if err != nil {
		t.Fatalf("issue session: %v", err)
	}
	apiToken, _, err := f.machine.Issue(t.Context(), "ci", user.ID,
		genDb.Entity{Type: genDb.EntityTypeOrganization, ID: org.ID}, []genDb.EntityScope{orgScope}, time.Hour)
	if err != nil {
		t.Fatalf("issue api token: %v", err)
	}
	if _, sessionErr := f.interceptor.authenticate(
		t.Context(), orgv1connect.OrgServiceGetOrgProcedure, withBearer(sessionToken),
	); sessionErr != nil {
		t.Fatalf("session token before suspension: %v", sessionErr)
	}

	if _, suspendErr := f.queries.SetUserStatus(t.Context(), genDb.SetUserStatusParams{
		ID: user.ID, Status: genDb.UserStatusSuspended,
	}); suspendErr != nil {
		t.Fatalf("suspend: %v", suspendErr)
	}

	_, authErr := f.interceptor.authenticate(
		t.Context(), orgv1connect.OrgServiceGetOrgProcedure, withBearer(sessionToken),
	)
	if code := connect.CodeOf(authErr); code != connect.CodeUnauthenticated {
		t.Fatalf("suspended session: code = %v (%v), want %v", code, authErr, connect.CodeUnauthenticated)
	}
	_, invalid := f.interceptor.authenticate(
		t.Context(), orgv1connect.OrgServiceGetOrgProcedure, withBearer("loco_s_invalid"),
	)
	if authErr.Error() != invalid.Error() {
		t.Fatalf("suspended session: refusal = %v, invalid credential = %v", authErr, invalid)
	}
	orgCtx, err := f.interceptor.authenticate(t.Context(), orgv1connect.OrgServiceGetOrgProcedure, withBearer(apiToken))
	if err != nil {
		t.Fatalf("org api token after its creator was suspended: %v", err)
	}
	if principal, ok := reqctx.PrincipalFrom(orgCtx); !ok || principal.Entity.ID != org.ID {
		t.Fatalf("api token principal = %+v, want org %s", principal, org.ID)
	}
}

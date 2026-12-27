//go:build conformance

package auth_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/validate"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/team-loco/loco/gen/go/loco/admin/v1/adminv1connect"

	"github.com/team-loco/loco/api/auth"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/interceptor"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/service"
	"github.com/team-loco/loco/api/tvm"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	"github.com/team-loco/loco/gen/go/loco/org/v1/orgv1connect"
	userv1 "github.com/team-loco/loco/gen/go/loco/user/v1"
	"github.com/team-loco/loco/gen/go/loco/user/v1/userv1connect"
	"github.com/team-loco/loco/internal/rpc"
)

const (
	dexClientToken = "loco-conformance"

	journeyOrgName = "Acme"
	journeyWebURL  = "https://app.loco.test"
	journeyTTL     = time.Hour

	carolEmail = "carol@dex.test"
	carolPass  = "carolpw"
	daveEmail  = "dave@dex.test"
	davePass   = "davepw"
	erinEmail  = "erin@dex.test"
	erinPass   = "erinpw"

	adminSubject = "configured-admin"
	adminEmail   = "admin@loco.test"
	adminIssuer  = "https://admin.loco.test"

	signupModeClosed = "closed"
	signupModeOpen   = "open"

	rejectedSignIn = "Sign-in failed."
)

type journeyAPI struct {
	pool     *pgxpool.Pool
	queries  *genDb.Queries
	verifier *auth.Verifier
	url      string
	admin    *rpc.Clients
	adminID  uuid.UUID
}

func newJourneyAPI(t *testing.T, mode string) *journeyAPI {
	t.Helper()
	pool := dbtest.NewPool(t)
	queries := genDb.New(pool)
	machine := tvm.NewVendingMachine(queries, tvm.Config{
		SessionAccessTokenDuration:  time.Hour,
		SessionRefreshTokenDuration: time.Hour,
		LastUsedUpdateInterval:      time.Hour,
	})

	issuers, err := auth.ParseIssuers(`[{"issuer":"` + dexURL + `","audience":"` + conformanceClientID + `"}]`)
	if err != nil {
		t.Fatalf("AUTH_ISSUERS: %v", err)
	}
	policy, err := auth.ParseSignupPolicy(mode)
	if err != nil {
		t.Fatalf("policy: %v", err)
	}
	verifier := auth.NewVerifier(http.DefaultClient, issuers)
	resolver := auth.NewResolver(pool, policy, limits.Defaults(), time.Hour)
	authorizer := authz.New(queries)

	server := connect.NewServer(
		interceptor.NewErrorInterceptor(),
		interceptor.NewContextInterceptor(0).Interceptor(),
		interceptor.NewAuthInterceptor(machine, verifier, resolver, authorizer,
			auth.StreamConfig{Interval: time.Minute, Timeout: time.Second},
		).Interceptor(),
		validate.NewServerInterceptor(),
	)
	invitations := service.InvitationConfig{TTL: journeyTTL, WebURL: journeyWebURL}
	orgs := service.NewOrgServer(pool, queries, invitations, limits.Defaults(), nil)
	orgv1connect.RegisterOrgServiceHandler(server, orgs)
	adminv1connect.RegisterOrgAdminServiceHandler(server, orgs)
	users := service.NewUserServer(pool, queries, machine, configv1.DeploymentMode_DEPLOYMENT_MODE_SELF_HOSTED)
	userv1connect.RegisterUserServiceHandler(server, users)
	adminv1connect.RegisterUserAdminServiceHandler(server, users)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	httpServer := httptest.NewServer(mux)
	t.Cleanup(httpServer.Close)

	openPolicy, err := auth.ParseSignupPolicy(signupModeOpen)
	if err != nil {
		t.Fatalf("policy: %v", err)
	}
	admins := auth.SystemRoles{Admins: []string{adminEmail}}
	if err = auth.SyncSystemRoles(t.Context(), pool, admins); err != nil {
		t.Fatalf("configure the system admin: %v", err)
	}
	admin, _, err := auth.NewResolver(pool, openPolicy, limits.Defaults(), time.Hour, auth.WithSystemRoles(admins)).
		Resolve(t.Context(), auth.Identity{
			Issuer: adminIssuer, Subject: adminSubject, Email: adminEmail, EmailVerified: true,
		})
	if err != nil {
		t.Fatalf("configured admin sign-in: %v", err)
	}
	session, _, err := machine.IssueSession(t.Context(), admin.ID, netip.Addr{}, "journey")
	if err != nil {
		t.Fatalf("admin session: %v", err)
	}
	return &journeyAPI{
		pool:     pool,
		queries:  queries,
		verifier: verifier,
		url:      httpServer.URL,
		admin:    rpc.NewHTTPClients(http.DefaultClient, httpServer.URL, session),
		adminID:  admin.ID,
	}
}

// existingAccount creates the account for the Dex identity behind email while signup is open.
func (a *journeyAPI) existingAccount(t *testing.T, email, password string) {
	t.Helper()
	openPolicy, err := auth.ParseSignupPolicy(signupModeOpen)
	if err != nil {
		t.Fatalf("policy: %v", err)
	}
	id, err := a.verifier.Verify(t.Context(), passwordGrant(dexURL+"/token", dexClientToken, email, password)(t))
	if err != nil {
		t.Fatalf("verify the Dex token for %s: %v", email, err)
	}
	if _, _, err = auth.NewResolver(a.pool, openPolicy, limits.Defaults(), time.Hour).
		Resolve(t.Context(), id); err != nil {
		t.Fatalf("existing account for %s: %v", email, err)
	}
}

func (a *journeyAPI) dexClients(t *testing.T, email, password string) *rpc.Clients {
	t.Helper()
	token := passwordGrant(dexURL+"/token", dexClientToken, email, password)(t)
	return rpc.NewHTTPClients(http.DefaultClient, a.url, token)
}

func requireRPCError(t *testing.T, err error, code connect.Code, messagePart string) {
	t.Helper()
	connectErr, ok := errors.AsType[*connect.Error](err)
	if !ok {
		t.Fatalf("error = %v, want a connect error", err)
	}
	if connectErr.Code() != code || !strings.Contains(connectErr.Message(), messagePart) {
		t.Fatalf("error = %s %q, want %s containing %q", connectErr.Code(), connectErr.Message(), code, messagePart)
	}
}

func wantLink(email string) string {
	return journeyWebURL + "/login?login_hint=" + strings.ReplaceAll(email, "@", "%40")
}

type sentInvitations struct {
	carol *orgv1.Invitation
	dave  *orgv1.Invitation
}

func TestInvitationsJourney(t *testing.T) {
	t.Parallel()
	api := newJourneyAPI(t, signupModeClosed)
	api.existingAccount(t, carolEmail, carolPass)
	api.existingAccount(t, daveEmail, davePass)
	ctx := t.Context()

	org, err := api.admin.Org.CreateOrg(ctx, &orgv1.CreateOrgRequest{Name: new(journeyOrgName)})
	if err != nil {
		t.Fatalf("step 1: create org: %v", err)
	}
	orgID := org.GetOrgId()
	t.Logf("step 1: admin created org %s (%s)", journeyOrgName, orgID)

	var sent sentInvitations
	for _, target := range []struct {
		email string
		into  **orgv1.Invitation
	}{{carolEmail, &sent.carol}, {daveEmail, &sent.dave}} {
		invited, inviteErr := api.admin.Org.InviteOrgMember(ctx, &orgv1.InviteOrgMemberRequest{
			OrgId: orgID, Email: target.email,
		})
		if inviteErr != nil {
			t.Fatalf("step 2: invite %s: %v", target.email, inviteErr)
		}
		invitation := invited.GetInvitation()
		if invitation.GetLink() != wantLink(target.email) {
			t.Fatalf("step 2: invitation for %s = %+v", target.email, invitation)
		}
		*target.into = invitation
	}
	t.Logf("step 2: admin invited %s and %s", carolEmail, daveEmail)

	if _, revokeErr := api.admin.Org.RevokeInvitation(ctx, &orgv1.RevokeInvitationRequest{
		Id: sent.dave.GetId(),
	}); revokeErr != nil {
		t.Fatalf("step 3: revoke: %v", revokeErr)
	}
	t.Logf("step 3: admin revoked the invitation for %s", daveEmail)

	api.signInSteps(t, orgID, sent.carol.GetId())
}

func TestInvitationsOpenSignup(t *testing.T) {
	t.Parallel()
	api := newJourneyAPI(t, signupModeOpen)
	erin := api.dexClients(t, erinEmail, erinPass)
	whoami, err := erin.User.WhoAmI(t.Context(), &userv1.WhoAmIRequest{})
	if err != nil {
		t.Fatalf("step 6 (open): erin whoami: %v", err)
	}
	if len(whoami.GetClaimedOrgs()) != 0 {
		t.Fatalf("step 6 (open): claimed orgs = %v", whoami.GetClaimedOrgs())
	}
	orgs, err := erin.Org.ListUserOrgs(t.Context(), &orgv1.ListUserOrgsRequest{UserId: whoami.GetUser().GetId()})
	if err != nil {
		t.Fatalf("step 6 (open): erin list orgs: %v", err)
	}
	if len(orgs.GetOrgs()) != 0 {
		t.Fatalf("step 6 (open): erin orgs = %v, want none", orgs.GetOrgs())
	}
	t.Logf("step 6 (open mode): erin created with no orgs")
}

func (a *journeyAPI) signInSteps(t *testing.T, orgID, carolInvitationID string) {
	t.Helper()
	ctx := t.Context()
	carol := a.dexClients(t, carolEmail, carolPass)
	whoami, err := carol.User.WhoAmI(ctx, &userv1.WhoAmIRequest{})
	if err != nil {
		t.Fatalf("step 4: carol whoami: %v", err)
	}
	carolID := whoami.GetUser().GetId()
	claimed := whoami.GetClaimedOrgs()
	if len(claimed) != 1 || claimed[0].GetOrgId() != orgID || claimed[0].GetOrgName() != journeyOrgName {
		t.Fatalf("step 4: claimed orgs = %v", claimed)
	}
	orgs, err := carol.Org.ListUserOrgs(ctx, &orgv1.ListUserOrgsRequest{UserId: carolID})
	if err != nil {
		t.Fatalf("step 4: carol list orgs: %v", err)
	}
	if len(orgs.GetOrgs()) != 1 || orgs.GetOrgs()[0].GetId() != orgID {
		t.Fatalf("step 4: carol orgs = %v", orgs.GetOrgs())
	}
	open, err := a.admin.Org.ListInvitations(ctx, &orgv1.ListInvitationsRequest{OrgId: orgID})
	if err != nil {
		t.Fatalf("step 4: list invitations: %v", err)
	}
	if len(open.GetInvitations()) != 0 {
		t.Fatalf("step 4: open invitations = %v, want none after claim and revoke", open.GetInvitations())
	}
	row, err := a.queries.GetInvitation(ctx, uuid.MustParse(carolInvitationID))
	if err != nil {
		t.Fatalf("step 4: load invitation: %v", err)
	}
	if row.ClaimedAt == nil || row.ClaimedBy == nil || row.ClaimedBy.String() != carolID {
		t.Fatalf("step 4: invitation claimed_by = %v claimed_at = %v", row.ClaimedBy, row.ClaimedAt)
	}
	t.Logf("step 4: carol signed in to her account via Dex, claimed %s, ListUserOrgs = [%s], invitation claimed_by her",
		journeyOrgName, journeyOrgName)

	dave := a.dexClients(t, daveEmail, davePass)
	daveWhoami, err := dave.User.WhoAmI(ctx, &userv1.WhoAmIRequest{})
	if err != nil {
		t.Fatalf("step 5: dave whoami: %v", err)
	}
	if len(daveWhoami.GetClaimedOrgs()) != 0 {
		t.Fatalf("step 5: dave claimed orgs = %v, want none from a revoked invitation", daveWhoami.GetClaimedOrgs())
	}
	daveOrgs, err := dave.Org.ListUserOrgs(ctx, &orgv1.ListUserOrgsRequest{UserId: daveWhoami.GetUser().GetId()})
	if err != nil {
		t.Fatalf("step 5: dave list orgs: %v", err)
	}
	if len(daveOrgs.GetOrgs()) != 0 {
		t.Fatalf("step 5: dave orgs = %v, want none", daveOrgs.GetOrgs())
	}
	t.Logf("step 5: dave signed in to his existing account via Dex, revoked invitation not claimed")

	erin := a.dexClients(t, erinEmail, erinPass)
	_, err = erin.User.WhoAmI(ctx, &userv1.WhoAmIRequest{})
	requireRPCError(t, err, connect.CodeUnauthenticated, rejectedSignIn)
	refusal := err.Error()
	if _, lookupErr := a.queries.GetUserByEmail(ctx, erinEmail); lookupErr == nil {
		t.Fatal("step 6: erin was provisioned")
	}
	t.Logf("step 6: erin rejected in closed mode, no user created")

	setStatus := func(status userv1.UserStatus) error {
		_, setErr := a.admin.UserAdmin.SetUserStatus(ctx, &adminv1.SetUserStatusRequest{
			Key: &adminv1.SetUserStatusRequest_Email{Email: carolEmail}, Status: status,
		})
		return setErr
	}
	if err = setStatus(userv1.UserStatus_USER_STATUS_SUSPENDED); err != nil {
		t.Fatalf("step 7: suspend: %v", err)
	}
	_, err = carol.User.WhoAmI(ctx, &userv1.WhoAmIRequest{})
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("step 7: suspended carol call = %v, want unauthenticated", err)
	}
	if err.Error() != refusal {
		t.Fatalf("sign-in refusals differ: %v, %s", err, refusal)
	}
	if err = setStatus(userv1.UserStatus_USER_STATUS_ACTIVE); err != nil {
		t.Fatalf("step 7: reinstate: %v", err)
	}
	if _, err = carol.User.WhoAmI(ctx, &userv1.WhoAmIRequest{}); err != nil {
		t.Fatalf("step 7: reinstated carol call: %v", err)
	}
	t.Logf("step 7: suspended carol rejected (unauthenticated), reinstated carol served")

	if _, err = a.admin.Org.RemoveOrgMember(ctx, &orgv1.RemoveOrgMemberRequest{
		OrgId: orgID, UserId: carolID,
	}); err != nil {
		t.Fatalf("step 8: remove member: %v", err)
	}
	again, err := carol.User.WhoAmI(ctx, &userv1.WhoAmIRequest{})
	if err != nil {
		t.Fatalf("step 8: carol after removal: %v", err)
	}
	if len(again.GetClaimedOrgs()) != 0 {
		t.Fatalf("step 8: claimed orgs after removal = %v", again.GetClaimedOrgs())
	}
	orgs, err = carol.Org.ListUserOrgs(ctx, &orgv1.ListUserOrgsRequest{UserId: carolID})
	if err != nil {
		t.Fatalf("step 8: carol list orgs: %v", err)
	}
	if len(orgs.GetOrgs()) != 0 {
		t.Fatalf("step 8: carol orgs after removal = %v, want none", orgs.GetOrgs())
	}
	t.Logf("step 8: admin removed carol, her claimed invitation did not re-add her")
}

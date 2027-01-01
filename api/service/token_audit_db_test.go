package service

import (
	"testing"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	secretv1 "github.com/team-loco/loco/gen/go/loco/secret/v1"
	tokenv1 "github.com/team-loco/loco/gen/go/loco/token/v1"
)

func TestPersonalTokenLifecycleIsInTheInstallationAudit(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server := NewTokenServer(f.pool, f.queries, f.machine, limits.Defaults())
	user := genDb.Entity{Type: genDb.EntityTypeUser, ID: f.ownerID}
	request := tokenRequest(user, genDb.ScopeRead)
	if _, err := server.CreateToken(f.owner, request); err != nil {
		t.Fatal(err)
	}
	if _, err := server.RevokeToken(f.owner, &tokenv1.RevokeTokenRequest{
		Name: request.GetName(), EntityType: request.GetEntityType(), EntityId: request.GetEntityId(),
	}); err != nil {
		t.Fatal(err)
	}
	org := genDb.Entity{Type: genDb.EntityTypeOrganization, ID: f.orgID}
	if _, err := server.CreateToken(f.owner, tokenRequest(org, genDb.ScopeRead)); err != nil {
		t.Fatal(err)
	}
	var personal, orgOwned int
	const count = "SELECT count(*) FROM audit_log WHERE action LIKE 'token.%' AND data->>'entityType' = $1"
	if err := f.pool.QueryRow(t.Context(), count, string(genDb.EntityTypeUser)).Scan(&personal); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(t.Context(), count, string(genDb.EntityTypeOrganization)).Scan(&orgOwned); err != nil {
		t.Fatal(err)
	}
	var personalInOrg int
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM audit_log WHERE action LIKE 'token.%'
AND data->>'entityType' = 'user' AND org_id IS NOT NULL`).Scan(&personalInOrg); err != nil {
		t.Fatal(err)
	}
	type tokenCounts struct{ personal, personalInOrg, orgOwned int }
	if got, want := (tokenCounts{personal, personalInOrg, orgOwned}), (tokenCounts{2, 0, 1}); got != want {
		t.Fatalf("token records: personal %d (%d in an organization), organization %d, want 2 (0) and 1",
			personal, personalInOrg, orgOwned)
	}
}

func TestConcurrentTokenRevocationsWriteOneAuditRecord(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server := NewTokenServer(f.pool, f.queries, f.machine, limits.Defaults())
	request := tokenRequest(genDb.Entity{Type: genDb.EntityTypeUser, ID: f.ownerID}, genDb.ScopeRead)
	_, err := server.CreateToken(f.owner, request)
	if err != nil {
		t.Fatal(err)
	}
	revoke := &tokenv1.RevokeTokenRequest{
		Name: request.GetName(), EntityType: request.GetEntityType(), EntityId: request.GetEntityId(),
	}
	holder, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rollbackOnCleanup(t, holder)
	const lock = "SELECT 1 FROM api_tokens WHERE name = $1 FOR UPDATE"
	if _, err = holder.Exec(t.Context(), lock, request.GetName()); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for range cap(results) {
		go func() { _, revokeErr := server.RevokeToken(f.owner, revoke); results <- revokeErr }()
	}
	dbtest.WaitForLockWaiters(t, f.pool, cap(results))
	if err = holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range cap(results) {
		if err = <-results; err != nil {
			t.Fatal(err)
		}
	}
	if _, err = server.RevokeToken(f.owner, revoke); err != nil {
		t.Fatalf("revoke a token that is gone: %v", err)
	}
	if got := f.eventCount(t, audit.TokenRevoked); got != 1 {
		t.Fatalf("%s records = %d, want 1", audit.TokenRevoked, got)
	}
}

func TestPersonalTokenActionsAreAuditedInTheOrganization(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	secrets := f.server(t, newTestKeyProvider(t, "k1"))
	user := genDb.Entity{Type: genDb.EntityTypeUser, ID: f.ownerID}
	ctx := f.tokenContext(t, user, []genDb.EntityScope{
		{EntityType: genDb.EntityTypeOrganization, EntityID: f.orgID, Scope: genDb.ScopeWrite},
		{EntityType: genDb.EntityTypeOrganization, EntityID: f.orgID, Scope: genDb.ScopeRead},
	})
	if _, err := secrets.SetSecrets(ctx, &secretv1.SetSecretsRequest{
		EnvironmentId: f.environmentID.String(),
		Values:        map[string]string{stripeKey: stripeValue},
	}); err != nil {
		t.Fatalf("set secret with a personal token: %v", err)
	}
	principal, _ := reqctx.PrincipalFrom(ctx)
	var actorType string
	var actorIsToken, inOrg bool
	const latest = `SELECT principal_type::text, principal_id = $1, org_id = $2 FROM audit_log WHERE action = 'secret.set'
ORDER BY seq DESC LIMIT 1`
	if err := f.pool.QueryRow(t.Context(), latest, principal.ActorID, f.orgID).
		Scan(&actorType, &actorIsToken, &inOrg); err != nil {
		t.Fatal(err)
	}
	if actorType != string(genDb.DeploymentActorTypeApiToken) || !actorIsToken || !inOrg {
		t.Fatalf("secret.set actor %s (token %t), in organization %t", actorType, actorIsToken, inOrg)
	}
}

package tvm_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/team-loco/loco/api/auth"
	"github.com/team-loco/loco/api/db/dbtest"
	queries "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/tvm"
	"github.com/team-loco/loco/internal/bearer"
)

func assertBearerFormat(t *testing.T, token, prefix string) {
	t.Helper()
	encoded, ok := strings.CutPrefix(token, prefix)
	if !ok {
		t.Fatalf("token %q lacks prefix %q", token, prefix)
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("decode %q: %v", token, err)
	}
	if len(raw) != bearer.Bytes {
		t.Fatalf("token %q carries %d random bytes, want %d", token, len(raw), bearer.Bytes)
	}
}

func digestOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func TestIssuedTokensCarryGeneratedBytesAndStoreOnlyHashes(t *testing.T) {
	t.Parallel()
	pool := dbtest.NewPool(t)
	q := queries.New(pool)
	machine := tvm.NewVendingMachine(q, tvm.Config{
		SessionAccessTokenDuration:  time.Hour,
		SessionRefreshTokenDuration: time.Hour,
		MaxAPITokenDuration:         time.Hour,
		LastUsedUpdateInterval:      time.Minute,
	})
	ctx := t.Context()

	resolver := auth.NewResolver(pool, auth.SignupPolicy{}, limits.Defaults(), time.Hour)
	user, _, err := resolver.Resolve(ctx, auth.Identity{
		Issuer: "https://issuer.test", Subject: "entropy", Email: "entropy@example.com", EmailVerified: true,
	})
	if err != nil {
		t.Fatalf("resolve user: %v", err)
	}
	grant := queries.AddUserScopeParams{
		UserID: user.ID, EntityType: queries.EntityTypeSystem, EntityID: uuid.Nil, Scope: queries.ScopeRead,
	}
	if grantErr := q.AddUserScope(ctx, grant); grantErr != nil {
		t.Fatalf("grant scope: %v", grantErr)
	}

	access, refresh, err := machine.IssueSession(ctx, user.ID, netip.Addr{}, "")
	if err != nil {
		t.Fatalf("issue session: %v", err)
	}
	assertBearerFormat(t, access, "loco_s_")
	assertBearerFormat(t, refresh, "loco_r_")

	entity := queries.Entity{Type: queries.EntityTypeUser, ID: user.ID}
	systemRead := queries.EntityScope{
		EntityType: queries.EntityTypeSystem,
		EntityID:   uuid.Nil,
		Scope:      queries.ScopeRead,
	}
	scopes := []queries.EntityScope{systemRead}
	apiToken, meta, err := machine.Issue(ctx, "entropy", user.ID, entity, scopes, time.Hour)
	if err != nil {
		t.Fatalf("issue api token: %v", err)
	}
	if meta.CreatedBy == nil || *meta.CreatedBy != user.ID {
		t.Fatalf("token creator = %v, want %s", meta.CreatedBy, user.ID)
	}
	if meta.Name != "entropy" || meta.EntityID != user.ID || meta.CreatedAt.IsZero() {
		t.Fatalf("issued metadata = %+v", meta)
	}
	assertBearerFormat(t, apiToken, "loco_k_")
	if meta.DisplaySuffix != apiToken[len(apiToken)-4:] {
		t.Fatalf("display suffix = %q", meta.DisplaySuffix)
	}
	var storedSuffix string
	row := pool.QueryRow(ctx,
		"SELECT display_suffix FROM api_tokens WHERE name = $1 AND entity_type = $2 AND entity_id = $3",
		meta.Name, entity.Type, entity.ID)
	if scanErr := row.Scan(&storedSuffix); scanErr != nil || storedSuffix != meta.DisplaySuffix {
		t.Fatalf("stored suffix = %q, err %v", storedSuffix, scanErr)
	}

	var sessionRows int
	row = pool.QueryRow(ctx,
		"SELECT count(*) FROM session_tokens WHERE access_token_hash = $1 AND refresh_token_hash = $2",
		digestOf(access), digestOf(refresh))
	if scanErr := row.Scan(&sessionRows); scanErr != nil || sessionRows != 1 {
		t.Fatalf("session hashes stored = %d, err %v", sessionRows, scanErr)
	}
	var apiRows int
	row = pool.QueryRow(ctx, "SELECT count(*) FROM api_tokens WHERE token_hash = $1", digestOf(apiToken))
	if scanErr := row.Scan(&apiRows); scanErr != nil || apiRows != 1 {
		t.Fatalf("api hash stored = %d, err %v", apiRows, scanErr)
	}
	var plaintextRows int
	row = pool.QueryRow(ctx, `SELECT
(SELECT count(*) FROM session_tokens WHERE access_token_hash = $1 OR refresh_token_hash = $2) +
(SELECT count(*) FROM api_tokens WHERE token_hash = $3)`, access, refresh, apiToken)
	if scanErr := row.Scan(&plaintextRows); scanErr != nil || plaintextRows != 0 {
		t.Fatalf("plaintext tokens stored = %d, err %v", plaintextRows, scanErr)
	}

	sessionPrincipal, err := machine.GetToken(ctx, access)
	if err != nil || sessionPrincipal.Entity.ID != user.ID {
		t.Fatalf("session lookup = %v, %v", sessionPrincipal.Entity, err)
	}
	apiPrincipal, err := machine.GetToken(ctx, apiToken)
	if err != nil || apiPrincipal.Entity.ID != user.ID {
		t.Fatalf("api token lookup = %v, %v", apiPrincipal.Entity, err)
	}
	newAccess, newRefresh, err := machine.Refresh(ctx, refresh, queries.SessionKindCli)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	assertBearerFormat(t, newAccess, "loco_s_")
	assertBearerFormat(t, newRefresh, "loco_r_")
}

func TestIssueRejectsADuplicateTokenName(t *testing.T) {
	t.Parallel()
	pool := dbtest.NewPool(t)
	q := queries.New(pool)
	machine := tvm.NewVendingMachine(q, tvm.Config{MaxAPITokenDuration: time.Hour})
	ctx := t.Context()

	resolver := auth.NewResolver(pool, auth.SignupPolicy{}, limits.Defaults(), time.Hour)
	user, _, err := resolver.Resolve(ctx, auth.Identity{
		Issuer: "https://issuer.test", Subject: "dupe", Email: "dupe@example.com", EmailVerified: true,
	})
	if err != nil {
		t.Fatalf("resolve user: %v", err)
	}
	entity := queries.Entity{Type: queries.EntityTypeUser, ID: user.ID}
	if _, _, err = machine.Issue(ctx, "dupe", user.ID, entity, []queries.EntityScope{}, time.Hour); err != nil {
		t.Fatalf("first issue: %v", err)
	}
	_, _, err = machine.Issue(ctx, "dupe", user.ID, entity, []queries.EntityScope{}, time.Hour)
	if !errors.Is(err, tvm.ErrTokenNameTaken) {
		t.Fatalf("second issue: got %v, want ErrTokenNameTaken", err)
	}
}

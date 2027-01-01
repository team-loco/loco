package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/secretkeys"
	"github.com/team-loco/loco/api/reqctx"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	secretv1 "github.com/team-loco/loco/gen/go/loco/secret/v1"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

const (
	stripeValue    = "live-value-4eC39HqLyjWDarjtT1zdp7dc"
	testMaxValue   = 64
	testMaxSecrets = 3

	testMaxPlacementBytes = 4096
	testLockTimeout       = 10 * time.Second
	testProviderName      = "test"
	testNonceSize         = 12
)

var (
	errTestWrongProvider = errors.New("wrapped key belongs to another provider")
	errTestUnknownKeyID  = errors.New("key id is not configured")
	errTestShortWrapped  = errors.New("wrapped key is shorter than a nonce")
)

type testKeyProvider struct {
	current string
	keys    map[string][]byte
}

func newTestKeyProvider(t *testing.T, ids ...string) secretkeys.Provider {
	t.Helper()
	return testKeys(ids...)
}

// testKeys is a provider of fixed keys, the first of ids current.
func testKeys(ids ...string) secretkeys.Provider {
	keys := make(map[string][]byte, len(ids))
	for _, id := range ids {
		keys[id] = bytes.Repeat([]byte(id[len(id)-1:]), secretkeys.KeySize)
	}
	return &testKeyProvider{current: ids[0], keys: keys}
}

func (*testKeyProvider) Name() string {
	return testProviderName
}

func (p *testKeyProvider) KeyID(context.Context) (string, error) {
	return p.current, nil
}

func (p *testKeyProvider) Wrap(_ context.Context, dek, aad []byte) (secretkeys.WrappedKey, error) {
	nonce, ciphertext, err := secretkeys.Seal(p.keys[p.current], dek, aad)
	if err != nil {
		return secretkeys.WrappedKey{}, err
	}
	wrapped := slices.Concat(nonce, ciphertext)
	return secretkeys.WrappedKey{Provider: testProviderName, KeyID: p.current, Bytes: wrapped}, nil
}

func (p *testKeyProvider) Unwrap(_ context.Context, wrapped secretkeys.WrappedKey, aad []byte) ([]byte, error) {
	if wrapped.Provider != testProviderName {
		return nil, errTestWrongProvider
	}
	key, ok := p.keys[wrapped.KeyID]
	if !ok {
		return nil, errTestUnknownKeyID
	}
	if len(wrapped.Bytes) < testNonceSize {
		return nil, errTestShortWrapped
	}
	return secretkeys.Open(key, wrapped.Bytes[:testNonceSize], wrapped.Bytes[testNonceSize:], aad)
}

func testSecretCounts() *configv1.CountLimits {
	counts := limits.Defaults()
	limits.SecretsPerEnvironment.Set(counts, testMaxSecrets)
	return counts
}

func testSecretConfig() SecretConfig {
	return SecretConfig{
		MaxValueBytes:     testMaxValue,
		MaxPlacementBytes: testMaxPlacementBytes,
		LockTimeout:       testLockTimeout,
	}
}

func (f *secretFixture) server(t *testing.T, provider secretkeys.Provider) *SecretServer {
	t.Helper()
	return NewSecretServer(f.pool, f.queries, provider, testSecretConfig(), testSecretCounts())
}

func (f *secretFixture) set(t *testing.T, server *SecretServer, values map[string]string) *secretv1.SetSecretsResponse {
	t.Helper()
	res, err := server.SetSecrets(f.owner, &secretv1.SetSecretsRequest{
		EnvironmentId: f.environmentID.String(), Values: values,
	})
	if err != nil {
		t.Fatalf("set secrets: %v", err)
	}
	return res
}

func (f *secretFixture) eventData(t *testing.T, eventType string) (map[string]any, string) {
	t.Helper()
	var raw []byte
	const latest = "SELECT data FROM audit_log WHERE action = $1 ORDER BY seq DESC LIMIT 1"
	if err := f.pool.QueryRow(t.Context(), latest, eventType).Scan(&raw); err != nil {
		t.Fatalf("event %s: %v", eventType, err)
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("decode event %s: %v", eventType, err)
	}
	return data, string(raw)
}

func TestSetSecretsStoresCiphertextAndBumpsVersions(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	provider := newTestKeyProvider(t, "k1")
	server := f.server(t, provider)

	before := environmentRevision(t, f.queries, f.environmentID)
	first := f.set(t, server, map[string]string{stripeKey: stripeValue, databaseURL: "postgres://x"})
	if first.GetRevision() != before+1 || len(first.GetVersions()) != 2 || first.GetVersions()[1].GetVersion() != 1 {
		t.Fatalf("first set = %+v, want revision %d and two names at version 1", first, before+1)
	}
	second := f.set(t, server, map[string]string{stripeKey: "rotated-value"})
	if second.GetRevision() != before+2 || second.GetVersions()[0].GetVersion() != 2 {
		t.Fatalf("second set = %+v, want revision %d and version 2", second, before+2)
	}

	rows, err := f.queries.ListSecretCiphertexts(t.Context(), genDb.ListSecretCiphertextsParams{
		EnvironmentID: f.environmentID, Names: []string{stripeKey},
	})
	if err != nil {
		t.Fatalf("ciphertexts: %v", err)
	}
	if bytes.Contains(rows[0].Ciphertext, []byte("live-value")) {
		t.Fatal("ciphertext contains the plaintext")
	}
	key, err := f.queries.GetEnvironmentKey(t.Context(), f.environmentID)
	if err != nil {
		t.Fatalf("environment key: %v", err)
	}
	wrapped := secretkeys.WrappedKey{Provider: key.Provider, KeyID: key.KekID, Bytes: key.WrappedDek}
	dek, err := provider.Unwrap(t.Context(), wrapped, secretkeys.DEKAAD(f.environmentID.String()))
	if err != nil {
		t.Fatalf("unwrap: %v", err)
	}
	aad := secretkeys.SecretAAD(f.workspaceID.String(), f.environmentID.String(), stripeKey, 2)
	plaintext, err := secretkeys.Open(dek, rows[0].Nonce, rows[0].Ciphertext, aad)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if string(plaintext) != "rotated-value" {
		t.Fatalf("plaintext = %q", plaintext)
	}

	listed, err := server.ListSecrets(f.owner, &secretv1.ListSecretsRequest{
		EnvironmentId: f.environmentID.String(),
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	secrets := listed.GetSecrets()
	if len(secrets) != 2 || secrets[1].GetName() != stripeKey || secrets[1].GetVersion() != 2 ||
		secrets[1].GetUpdatedByType() != string(genDb.EntityTypeUser) ||
		secrets[1].GetUpdatedById() != f.ownerID.String() {
		t.Fatalf("listed = %+v, want STRIPE_KEY at version 2 by the owner", secrets)
	}
	data, raw := f.eventData(t, "secret.set")
	if strings.Contains(raw, "value") || data["revision"] != float64(second.GetRevision()) ||
		!strings.Contains(raw, stripeKey) {
		t.Fatalf("secret.set data = %s, want names and revision %d without values", raw, second.GetRevision())
	}
}

func TestSetSecretsEnforcesLimits(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server := f.server(t, newTestKeyProvider(t, "k1"))
	_, err := server.SetSecrets(f.owner, &secretv1.SetSecretsRequest{
		EnvironmentId: f.environmentID.String(),
		Values:        map[string]string{"BIG": strings.Repeat("x", testMaxValue+1)},
	})
	if code := wireCode(err); code != connect.CodeInvalidArgument {
		t.Fatalf("oversized value: code = %v, want InvalidArgument", code)
	}
	f.set(t, server, map[string]string{"A": "1", "B": "2"})
	_, err = server.SetSecrets(f.owner, &secretv1.SetSecretsRequest{
		EnvironmentId: f.environmentID.String(),
		Values:        map[string]string{"B": "2", "C": "3", "D": "4"},
	})
	if code := wireCode(err); code != connect.CodeResourceExhausted {
		t.Fatalf("fourth name: code = %v, want ResourceExhausted", code)
	}
	if names := f.names(t); len(names) != 2 {
		t.Fatalf("names after the refused set = %v, want the two from before", names)
	}
}

func (f *secretFixture) raiseSecretLimit(t *testing.T, value int32) {
	t.Helper()
	counts := &configv1.CountLimits{}
	limits.SecretsPerEnvironment.Set(counts, value)
	admin := reqctx.WithPrincipal(t.Context(), reqctx.Principal{
		Entity: genDb.Entity{Type: genDb.EntityTypeUser, ID: f.ownerID},
		Scopes: []genDb.EntityScope{{EntityType: genDb.EntityTypeSystem, Scope: genDb.ScopeAdmin}},
	})
	_, err := NewOrgServer(f.pool, f.queries, InvitationConfig{}, limits.Defaults(), nil).SetOrgLimits(
		admin,
		&adminv1.SetOrgLimitsRequest{
			OrgId:      f.orgID.String(),
			Limits:     counts,
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{string(limits.SecretsPerEnvironment.Field)}},
			Reason:     "test",
		},
	)
	if err != nil {
		t.Fatalf("raise secret limit: %v", err)
	}
}

func TestSecretRequestsOverTheLimitChangeNothing(t *testing.T) {
	f := newSecretFixture(t)
	server := f.server(t, newTestKeyProvider(t, "k1"))
	f.set(t, server, map[string]string{"A": "1"})
	over := []string{"A", "B", "C", "D"}
	values := map[string]string{}
	for _, name := range over {
		values[name] = "1"
	}
	_, setErr := server.SetSecrets(f.owner, &secretv1.SetSecretsRequest{
		EnvironmentId: f.environmentID.String(), Values: values,
	})
	_, deleteErr := server.DeleteSecrets(f.owner, &secretv1.DeleteSecretsRequest{
		EnvironmentId: f.environmentID.String(), Names: over,
	})
	for _, err := range []error{setErr, deleteErr} {
		if code := wireCode(err); code != connect.CodeResourceExhausted {
			t.Errorf("%d names: code = %v, want ResourceExhausted", len(over), code)
		}
	}
	if names := f.names(t); len(names) != 1 {
		t.Fatalf("names after the refused requests = %v, want only A", names)
	}
	if f.eventCount(t, audit.SecretDeleted) != 0 {
		t.Fatal("a refused delete recorded an event")
	}
}

func TestRaisedOrgLimitAllowsLargerSecretRequests(t *testing.T) {
	f := newSecretFixture(t)
	server := f.server(t, newTestKeyProvider(t, "k1"))
	f.raiseSecretLimit(t, testMaxSecrets+2)
	names := []string{"A", "B", "C", "D", "E"}
	values := map[string]string{}
	for _, name := range names {
		values[name] = "1"
	}
	f.set(t, server, values)
	_, err := server.DeleteSecrets(f.owner, &secretv1.DeleteSecretsRequest{
		EnvironmentId: f.environmentID.String(), Names: names,
	})
	if err != nil {
		t.Fatalf("delete %d names under the raised limit: %v", len(names), err)
	}
	if remaining := f.names(t); len(remaining) != 0 {
		t.Fatalf("names after the delete = %v, want none", remaining)
	}
}

func TestDeleteSecretsRemovesNamesAndBumpsRevision(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server := f.server(t, newTestKeyProvider(t, "k1"))
	set := f.set(t, server, map[string]string{"A": "1", "B": "2"})

	_, err := server.DeleteSecrets(f.owner, &secretv1.DeleteSecretsRequest{
		EnvironmentId: f.environmentID.String(), Names: []string{"A", missingName},
	})
	if code := wireCode(err); code != connect.CodeNotFound {
		t.Fatalf("delete with a missing name: code = %v, want NotFound", code)
	}
	if names := f.names(t); len(names) != 2 {
		t.Fatalf("names after the refused delete = %v, want both", names)
	}

	res, err := server.DeleteSecrets(f.owner, &secretv1.DeleteSecretsRequest{
		EnvironmentId: f.environmentID.String(), Names: []string{"A"},
	})
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if res.GetRevision() != set.GetRevision()+1 {
		t.Fatalf("revision = %d, want %d", res.GetRevision(), set.GetRevision()+1)
	}
	if names := f.names(t); len(names) != 1 || names[0] != "B" {
		t.Fatalf("names = %v, want B", names)
	}
	if data, raw := f.eventData(t, "secret.deleted"); data["revision"] != float64(res.GetRevision()) ||
		!strings.Contains(raw, `"A"`) || data["environmentId"] != f.environmentID.String() {
		t.Fatalf("secret.deleted data = %s, want name A in the environment at revision %d", raw, res.GetRevision())
	}
	var subjectType string
	var subjectID uuid.UUID
	const latest = "SELECT target_type, target_id FROM audit_log WHERE action = $1 ORDER BY seq DESC LIMIT 1"
	if err := f.pool.QueryRow(t.Context(), latest, "secret.deleted").Scan(&subjectType, &subjectID); err != nil {
		t.Fatalf("secret.deleted subject: %v", err)
	}
	if subjectType != "environment" || subjectID != f.environmentID {
		t.Fatalf("secret.deleted subject = %s %s, want the environment", subjectType, subjectID)
	}
}

func TestRewrapEnvironmentKeysUsesTheCurrentKey(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	f.set(t, f.server(t, newTestKeyProvider(t, "k1")), map[string]string{"A": "1"})
	admin := secretAuthzContext(t, genDb.EntityScope{EntityType: genDb.EntityTypeSystem, Scope: genDb.ScopeAdmin})

	rotated := f.server(t, newTestKeyProvider(t, "k2", "k1"))
	res, err := rotated.RewrapEnvironmentKeys(admin, &adminv1.RewrapEnvironmentKeysRequest{})
	if err != nil {
		t.Fatalf("rewrap: %v", err)
	}
	if res.GetRewrapped() != 1 || res.GetSkipped() != 0 {
		t.Fatalf("rewrap = %+v, want one rewrapped", res)
	}
	key, err := f.queries.GetEnvironmentKey(t.Context(), f.environmentID)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	if key.KekID != "k2" || key.RewrappedAt == nil {
		t.Fatalf("key = %+v, want kek k2 with rewrapped_at", key)
	}
	data, raw := f.eventData(t, "secret_key.rewrapped")
	if data["kekId"] != "k2" || data["environmentId"] != f.environmentID.String() || data["newDek"] != false {
		t.Fatalf("secret_key.rewrapped data = %s, want kekId k2 for the environment without a new DEK", raw)
	}

	withoutK1 := f.server(t, newTestKeyProvider(t, "k2"))
	bumped := f.set(t, withoutK1, map[string]string{"A": "2"})
	if bumped.GetVersions()[0].GetVersion() != 2 {
		t.Fatalf("set after rewrap = %+v, want version 2", bumped)
	}
	again, err := withoutK1.RewrapEnvironmentKeys(admin, &adminv1.RewrapEnvironmentKeysRequest{})
	if err != nil {
		t.Fatalf("rewrap again: %v", err)
	}
	if again.GetRewrapped() != 0 || again.GetSkipped() != 0 {
		t.Fatalf("second rewrap = %+v, want nothing to do", again)
	}

	stale := f.environment(t, f.workspaceID, "staging")
	staleFixture := *f
	staleFixture.environmentID = stale
	staleFixture.set(t, f.server(t, newTestKeyProvider(t, "k0")), map[string]string{"A": "1"})
	skipped, err := withoutK1.RewrapEnvironmentKeys(admin, &adminv1.RewrapEnvironmentKeysRequest{})
	if err != nil {
		t.Fatalf("rewrap with a retired key: %v", err)
	}
	ids := skipped.GetSkippedEnvironmentIds()
	if skipped.GetSkipped() != 1 || skipped.GetRewrapped() != 0 || len(ids) != 1 || ids[0] != stale.String() {
		t.Fatalf("rewrap with a retired key = %+v, want %s skipped", skipped, stale)
	}
}

func TestSetSecretsOnUnknownEnvironment(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server := f.server(t, newTestKeyProvider(t, "k1"))
	_, err := server.SetSecrets(f.owner, &secretv1.SetSecretsRequest{
		EnvironmentId: "0199c3f0-0000-7000-8000-000000000000",
		Values:        map[string]string{"A": "1"},
	})
	if code := wireCode(err); code != connect.CodeNotFound {
		t.Fatalf("code = %v, want NotFound", code)
	}
}

const (
	alphaKey       = "ALPHA"
	betaKey        = "BETA"
	unusedKey      = "OTHER"
	unusedValue    = "unread"
	concurrentSets = 6
)

func (f *secretFixture) serverWith(t *testing.T, provider secretkeys.Provider, config SecretConfig) *SecretServer {
	t.Helper()
	return NewSecretServer(f.pool, f.queries, provider, config, testSecretCounts())
}

func (f *secretFixture) declare(t *testing.T, resourceID uuid.UUID, names ...string) {
	t.Helper()
	ctx := t.Context()
	dbtest.SeedRegion(t, f.pool, testRegion)
	var clusterID uuid.UUID
	err := f.pool.QueryRow(ctx, `
INSERT INTO clusters (platforms, name, region, provider, is_active, is_default)
VALUES (ARRAY['linux/amd64'], $1, $2, 'kind', true, true)
RETURNING id`, "c-"+resourceID.String(), testRegion).Scan(&clusterID)
	if err != nil {
		t.Fatalf("cluster: %v", err)
	}
	_, err = f.queries.UpsertPlacement(ctx, genDb.UpsertPlacementParams{
		ResourceID: resourceID, ClusterID: clusterID, Region: testRegion, DesiredSpec: []byte("{}"),
		EnvironmentID: f.environmentID, SecretEnv: secretEnvOf(names),
	})
	if err != nil {
		t.Fatalf("placement: %v", err)
	}
}

func (f *secretFixture) names(t *testing.T) []string {
	t.Helper()
	rows, err := f.queries.ListSecrets(t.Context(), f.environmentID)
	if err != nil {
		t.Fatalf("names: %v", err)
	}
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		names = append(names, row.Name)
	}
	return names
}

func (f *secretFixture) plaintext(t *testing.T, provider secretkeys.Provider, name string) (string, int32) {
	t.Helper()
	rows, err := f.queries.ListSecretCiphertexts(t.Context(), genDb.ListSecretCiphertextsParams{
		EnvironmentID: f.environmentID, Names: []string{name},
	})
	if err != nil || len(rows) != 1 {
		t.Fatalf("ciphertext of %s: rows=%d err=%v", name, len(rows), err)
	}
	key, err := f.queries.GetEnvironmentKey(t.Context(), f.environmentID)
	if err != nil {
		t.Fatalf("environment key: %v", err)
	}
	wrapped := secretkeys.WrappedKey{Provider: key.Provider, KeyID: key.KekID, Bytes: key.WrappedDek}
	dek, err := provider.Unwrap(t.Context(), wrapped, secretkeys.DEKAAD(f.environmentID.String()))
	if err != nil {
		t.Fatalf("unwrap: %v", err)
	}
	aad := secretkeys.SecretAAD(
		f.workspaceID.String(),
		f.environmentID.String(),
		name,
		rows[0].Version,
	)
	plaintext, err := secretkeys.Open(dek, rows[0].Nonce, rows[0].Ciphertext, aad)
	if err != nil {
		t.Fatalf("open %s at version %d: %v", name, rows[0].Version, err)
	}
	return string(plaintext), rows[0].Version
}

func (f *secretFixture) eventCount(t *testing.T, eventType string) int {
	t.Helper()
	var count int
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM audit_log WHERE action = $1`, eventType).
		Scan(&count); err != nil {
		t.Fatalf("count events: %v", err)
	}
	return count
}

func TestConcurrentSetsOfOneNameGetConsecutiveVersionsAndStayDecryptable(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	provider := newTestKeyProvider(t, "k1")
	server := f.server(t, provider)

	versions := make([]int, concurrentSets)
	values := make([]string, concurrentSets)
	var group sync.WaitGroup
	for i := range concurrentSets {
		values[i] = fmt.Sprintf("value-%d", i)
		group.Go(func() {
			res, err := server.SetSecrets(f.owner, &secretv1.SetSecretsRequest{
				EnvironmentId: f.environmentID.String(),
				Values:        map[string]string{stripeKey: values[i]},
			})
			if err != nil {
				t.Errorf("set %d: %v", i, err)
				return
			}
			versions[i] = int(res.GetVersions()[0].GetVersion())
		})
	}
	group.Wait()
	if t.Failed() {
		return
	}

	sorted := slices.Sorted(slices.Values(versions))
	for i, version := range sorted {
		if version != i+1 {
			t.Fatalf("versions = %v, want 1..%d each once", sorted, concurrentSets)
		}
	}
	got, version := f.plaintext(t, provider, stripeKey)
	winner := slices.Index(versions, int(version))
	if version != concurrentSets || winner < 0 || got != values[winner] {
		t.Fatalf(
			"stored value %q at version %d, want the value of the set that got version %d",
			got,
			version,
			concurrentSets,
		)
	}
}

func TestSetSecretsOfAnUnchangedValueChangesNothing(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	provider := newTestKeyProvider(t, "k1")
	server := f.server(t, provider)
	first := f.set(t, server, map[string]string{stripeKey: stripeValue})
	before, err := f.queries.ListSecretCiphertexts(t.Context(), genDb.ListSecretCiphertextsParams{
		EnvironmentID: f.environmentID, Names: []string{stripeKey},
	})
	if err != nil {
		t.Fatalf("ciphertexts: %v", err)
	}

	again := f.set(t, server, map[string]string{stripeKey: stripeValue})
	if again.GetRevision() != first.GetRevision() || again.GetVersions()[0].GetVersion() != 1 {
		t.Fatalf("identical set = %+v, want revision %d and version 1", again, first.GetRevision())
	}
	after, err := f.queries.ListSecretCiphertexts(t.Context(), genDb.ListSecretCiphertextsParams{
		EnvironmentID: f.environmentID, Names: []string{stripeKey},
	})
	if err != nil {
		t.Fatalf("ciphertexts: %v", err)
	}
	if !bytes.Equal(before[0].Nonce, after[0].Nonce) || after[0].Version != 1 {
		t.Fatal("an identical set re-encrypted the row or bumped its version")
	}
	if n := f.eventCount(t, "secret.set"); n != 1 {
		t.Fatalf("secret.set events = %d, want 1", n)
	}

	mixed := f.set(t, server, map[string]string{stripeKey: stripeValue, databaseURL: "postgres://x"})
	if mixed.GetRevision() != first.GetRevision()+1 {
		t.Fatalf("mixed set revision = %d, want %d", mixed.GetRevision(), first.GetRevision()+1)
	}
	if mixed.GetVersions()[1].GetName() != stripeKey || mixed.GetVersions()[1].GetVersion() != 1 {
		t.Fatalf("mixed set versions = %+v, want STRIPE_KEY still at version 1", mixed.GetVersions())
	}
	data, _ := f.eventData(t, "secret.set")
	if names, ok := data["names"].([]any); !ok || len(names) != 1 || names[0] != databaseURL {
		t.Fatalf("secret.set names = %v, want only the changed name", data["names"])
	}
}

func TestSetSecretsListsEachVersionOnceAfterADeadlock(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server := f.server(t, newTestKeyProvider(t, "k1"))
	// A sequence keeps its value when a transaction rolls back, so only the first write deadlocks.
	if _, err := f.pool.Exec(t.Context(), `
		CREATE SEQUENCE secret_writes;
		CREATE FUNCTION deadlock_once() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF nextval('secret_writes') = 1 THEN
				RAISE 'deadlock detected' USING ERRCODE = 'deadlock_detected';
			END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER deadlock_once BEFORE INSERT ON secrets
		FOR EACH STATEMENT EXECUTE FUNCTION deadlock_once()`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	resp := f.set(t, server, map[string]string{"A": "1", "B": "2"})

	got := make([]string, 0, len(resp.GetVersions()))
	for _, version := range resp.GetVersions() {
		got = append(got, fmt.Sprintf("%s:%d", version.GetName(), version.GetVersion()))
	}
	slices.Sort(got)
	if want := []string{"A:1", "B:1"}; !slices.Equal(got, want) {
		t.Fatalf("versions = %v, want %v", got, want)
	}
}

func TestSetSecretsRefusesAServiceOverItsAggregateLimit(t *testing.T) {
	f := newSecretFixture(t)
	provider := newTestKeyProvider(t, "k1")
	const serviceLimit = 40
	server := f.serverWith(t, provider, SecretConfig{
		MaxValueBytes: testMaxValue, MaxPlacementBytes: serviceLimit,
		LockTimeout: testLockTimeout,
	})
	f.declare(t, f.resourceID, alphaKey, betaKey)
	f.set(t, server, map[string]string{alphaKey: strings.Repeat("a", 10), betaKey: strings.Repeat("b", 10)})

	_, err := server.SetSecrets(f.owner, &secretv1.SetSecretsRequest{
		EnvironmentId: f.environmentID.String(),
		Values:        map[string]string{alphaKey: strings.Repeat("a", 30)},
	})
	if code := wireCode(err); code != connect.CodeFailedPrecondition {
		t.Fatalf("oversized placement: err = %v, want FailedPrecondition", err)
	}
	got, version := f.plaintext(t, provider, alphaKey)
	if version != 1 || got != strings.Repeat("a", 10) {
		t.Fatalf("ALPHA = %q at version %d after the refused set, want the original at version 1", got, version)
	}
}

func TestSetSecretsOnAnEnvironmentDeletedWhileWaitingForItsLockIsNotFound(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server := f.server(t, newTestKeyProvider(t, "k1"))
	f.set(t, server, map[string]string{alphaKey: "1"})

	holder, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	rollbackOnCleanup(t, holder)
	held := f.queries.WithTx(holder)
	if lockErr := held.LockWorkspaceEnvironments(t.Context(), f.workspaceID); lockErr != nil {
		t.Fatalf("hold the environment rows: %v", lockErr)
	}

	result := make(chan error, 1)
	go func() {
		_, setErr := server.SetSecrets(f.owner, &secretv1.SetSecretsRequest{
			EnvironmentId: f.environmentID.String(),
			Values:        map[string]string{alphaKey: "2"},
		})
		result <- setErr
	}()
	dbtest.WaitForLockWaiters(t, f.pool, 1)
	if deleteErr := held.DeleteEnvironment(t.Context(), f.environmentID); deleteErr != nil {
		t.Fatalf("delete environment: %v", deleteErr)
	}
	if commitErr := holder.Commit(t.Context()); commitErr != nil {
		t.Fatalf("commit: %v", commitErr)
	}
	if code := wireCode(<-result); code != connect.CodeNotFound {
		t.Fatalf("set on a deleted environment: code = %v, want NotFound", code)
	}
}

func (f *secretFixture) resourceTokenContext(t *testing.T) context.Context {
	t.Helper()
	resource := genDb.Entity{Type: genDb.EntityTypeResource, ID: f.resourceID}
	scopes := []genDb.EntityScope{
		{EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeWrite},
		{EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeRead},
	}
	return f.tokenContext(t, resource, scopes)
}

func TestResourceTokenCannotManageEnvironmentSecrets(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server := f.server(t, newTestKeyProvider(t, "k1"))
	ctx := f.resourceTokenContext(t)

	_, err := server.SetSecrets(ctx, &secretv1.SetSecretsRequest{
		EnvironmentId: f.environmentID.String(),
		Values:        map[string]string{stripeKey: stripeValue},
	})
	if code := wireCode(err); code != connect.CodeNotFound {
		t.Fatalf("set: code = %v, want NotFound", code)
	}
	_, err = server.ListSecrets(ctx, &secretv1.ListSecretsRequest{EnvironmentId: f.environmentID.String()})
	if code := wireCode(err); code != connect.CodeNotFound {
		t.Fatalf("list: code = %v, want NotFound", code)
	}
}

func TestSecretOperationsAbortWhenALockTimesOut(t *testing.T) {
	holders := []struct {
		name string
		hold func(ctx context.Context, f *secretFixture, queries *genDb.Queries) error
	}{
		{
			name: "environment key row",
			hold: func(ctx context.Context, f *secretFixture, queries *genDb.Queries) error {
				_, err := queries.LockEnvironmentKey(ctx, f.environmentID)
				return err
			},
		},
		{
			name: "workspace environments",
			hold: func(ctx context.Context, f *secretFixture, queries *genDb.Queries) error {
				err := queries.LockWorkspaceEnvironments(ctx, f.workspaceID)
				return err
			},
		},
	}
	for _, holder := range holders {
		t.Run(holder.name, func(t *testing.T) {
			f := newSecretFixture(t)
			provider := newTestKeyProvider(t, "k1")
			server := f.serverWith(t, provider, SecretConfig{
				MaxValueBytes: testMaxValue, MaxPlacementBytes: testMaxPlacementBytes,
				LockTimeout: 100 * time.Millisecond,
			})
			f.set(t, server, map[string]string{alphaKey: "1"})
			tx, err := f.pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			rollbackOnCleanup(t, tx)
			if lockErr := holder.hold(t.Context(), f, f.queries.WithTx(tx)); lockErr != nil {
				t.Fatalf("hold the lock: %v", lockErr)
			}

			_, err = server.SetSecrets(f.owner, &secretv1.SetSecretsRequest{
				EnvironmentId: f.environmentID.String(),
				Values:        map[string]string{alphaKey: "2"},
			})
			if code := wireCode(err); code != connect.CodeAborted {
				t.Fatalf("set under a held lock: code = %v, want Aborted", code)
			}
			_, err = server.DeleteSecrets(f.owner, &secretv1.DeleteSecretsRequest{
				EnvironmentId: f.environmentID.String(), Names: []string{alphaKey},
			})
			if code := wireCode(err); code != connect.CodeAborted {
				t.Fatalf("delete under a held lock: code = %v, want Aborted", code)
			}
		})
	}
}

func TestSecretWritesWaitOutLocksOutsideTheSecretLocks(t *testing.T) {
	f := newSecretFixture(t)
	config := SecretConfig{
		MaxValueBytes: testMaxValue, MaxPlacementBytes: testMaxPlacementBytes,
		LockTimeout: 100 * time.Millisecond,
	}
	server := f.serverWith(t, newTestKeyProvider(t, "k1"), config)
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	rollbackOnCleanup(t, tx)
	if _, err = tx.Exec(t.Context(), "LOCK TABLE audit_log IN SHARE MODE"); err != nil {
		t.Fatalf("lock events: %v", err)
	}
	set := make(chan error, 1)
	go func() {
		_, setErr := server.SetSecrets(f.owner, &secretv1.SetSecretsRequest{
			EnvironmentId: f.environmentID.String(),
			Values:        map[string]string{alphaKey: "1"},
		})
		set <- setErr
	}()
	dbtest.WaitForLockWaiters(t, f.pool, 1)
	// The write waits on the events lock for longer than the secret lock timeout.
	time.Sleep(2 * config.LockTimeout)
	if err = tx.Rollback(t.Context()); err != nil {
		t.Fatalf("release events: %v", err)
	}
	if err = <-set; err != nil {
		t.Fatalf("set secrets: %v", err)
	}
}

func TestSetSecretsFailsClosedOnAnUnknownFormatVersion(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server := f.server(t, newTestKeyProvider(t, "k1"))
	f.set(t, server, map[string]string{alphaKey: "1"})
	if _, err := f.pool.Exec(t.Context(), `UPDATE secrets SET format_version = 2`); err != nil {
		t.Fatalf("bump format version: %v", err)
	}
	_, err := server.SetSecrets(f.owner, &secretv1.SetSecretsRequest{
		EnvironmentId: f.environmentID.String(),
		Values:        map[string]string{alphaKey: "1"},
	})
	if code := wireCode(err); code != connect.CodeInternal {
		t.Fatalf("set over an unknown format: code = %v, want Internal", code)
	}
	if _, execErr := f.pool.Exec(t.Context(), `UPDATE secrets SET format_version = 1;
UPDATE environment_keys SET format_version = 2`); execErr != nil {
		t.Fatalf("bump key format version: %v", execErr)
	}
	_, err = server.SetSecrets(f.owner, &secretv1.SetSecretsRequest{
		EnvironmentId: f.environmentID.String(),
		Values:        map[string]string{alphaKey: "2"},
	})
	if code := wireCode(err); code != connect.CodeInternal {
		t.Fatalf("set under an unknown key format: code = %v, want Internal", code)
	}
}

func (f *secretFixture) workspaceTokenContext(t *testing.T) context.Context {
	t.Helper()
	workspace := genDb.Entity{Type: genDb.EntityTypeWorkspace, ID: f.workspaceID}
	scopes := []genDb.EntityScope{
		{EntityType: genDb.EntityTypeWorkspace, EntityID: f.workspaceID, Scope: genDb.ScopeWrite},
		{EntityType: genDb.EntityTypeWorkspace, EntityID: f.workspaceID, Scope: genDb.ScopeRead},
	}
	return f.tokenContext(t, workspace, scopes)
}

func (f *secretFixture) tokenContext(t *testing.T, entity genDb.Entity, scopes []genDb.EntityScope) context.Context {
	t.Helper()
	token, _, err := f.machine.Issue(f.owner, "ci", f.ownerID, entity, scopes, time.Hour)
	if err != nil {
		t.Fatalf("issue %s token: %v", entity.Type, err)
	}
	principal, err := f.machine.GetToken(t.Context(), token)
	if err != nil {
		t.Fatalf("resolve %s token: %v", entity.Type, err)
	}
	return reqctx.WithPrincipal(t.Context(), principal)
}

func TestWorkspaceTokenSetsListsAndDeletesSecrets(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server := f.server(t, newTestKeyProvider(t, "k1"))
	ctx := f.workspaceTokenContext(t)
	environmentID := f.environmentID.String()

	_, err := server.SetSecrets(ctx, &secretv1.SetSecretsRequest{
		EnvironmentId: environmentID, Values: map[string]string{stripeKey: stripeValue},
	})
	if err != nil {
		t.Fatalf("set with a workspace token: %v", err)
	}
	listed, err := server.ListSecrets(ctx, &secretv1.ListSecretsRequest{
		EnvironmentId: environmentID,
	})
	if err != nil {
		t.Fatalf("list with a workspace token: %v", err)
	}
	secrets := listed.GetSecrets()
	workspaceType := string(genDb.EntityTypeWorkspace)
	if len(secrets) != 1 || secrets[0].GetUpdatedByType() != workspaceType ||
		secrets[0].GetUpdatedById() != f.workspaceID.String() {
		t.Fatalf("listed = %+v, want STRIPE_KEY set by the workspace", secrets)
	}
	var actorType string
	var actorID uuid.UUID
	const latestSet = "SELECT principal_type::text, principal_id FROM audit_log WHERE action = $1 " +
		"ORDER BY seq DESC LIMIT 1"
	if scanErr := f.pool.QueryRow(t.Context(), latestSet, "secret.set").Scan(&actorType, &actorID); scanErr != nil {
		t.Fatalf("secret.set event: %v", scanErr)
	}
	principal, ok := reqctx.PrincipalFrom(ctx)
	if !ok {
		t.Fatal("token context has no principal")
	}
	if actorType != string(genDb.DeploymentActorTypeApiToken) || actorID != principal.ActorID {
		t.Fatalf("secret.set actor = %s %s, want api_token %s", actorType, actorID, principal.ActorID)
	}

	f.set(t, server, map[string]string{stripeKey: "owner-rotation"})
	var creatorType, updaterType string
	var creatorID, updaterID uuid.UUID
	const attribution = `SELECT c.principal_type::text, c.principal_id, u.principal_type::text, u.principal_id
FROM secrets s
JOIN audit_log c ON c.id = s.created_by_audit_id AND c.action = 'secret.set'
JOIN audit_log u ON u.id = s.updated_by_audit_id AND u.action = 'secret.set'
WHERE s.environment_id = $1 AND s.name = $2`
	if scanErr := f.pool.QueryRow(t.Context(), attribution, f.environmentID, stripeKey).
		Scan(&creatorType, &creatorID, &updaterType, &updaterID); scanErr != nil {
		t.Fatalf("secret attribution: %v", scanErr)
	}
	if creatorType != string(genDb.PrincipalTypeApiToken) || creatorID != principal.ActorID {
		t.Fatalf("secret created by the record of %s %s, want the workspace token", creatorType, creatorID)
	}
	if updaterType != string(genDb.PrincipalTypeUser) || updaterID != f.ownerID {
		t.Fatalf("secret updated by the record of %s %s, want the user", updaterType, updaterID)
	}
	rotated, err := server.ListSecrets(ctx, &secretv1.ListSecretsRequest{EnvironmentId: environmentID})
	if err != nil {
		t.Fatal(err)
	}
	if got := rotated.GetSecrets()[0]; got.GetUpdatedByType() != string(genDb.EntityTypeUser) ||
		got.GetUpdatedById() != f.ownerID.String() {
		t.Fatalf("listed after rotation = %+v, want STRIPE_KEY set by the user", got)
	}

	_, err = server.DeleteSecrets(ctx, &secretv1.DeleteSecretsRequest{
		EnvironmentId: environmentID, Names: []string{stripeKey},
	})
	if err != nil {
		t.Fatalf("delete with a workspace token: %v", err)
	}
}

func TestSecretEventsStayInTheirEnvironment(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server := f.server(t, newTestKeyProvider(t, "k1"))
	stagingID := f.environment(t, f.workspaceID, stagingName)
	for _, environmentID := range []uuid.UUID{f.environmentID, stagingID} {
		request := &secretv1.SetSecretsRequest{
			EnvironmentId: environmentID.String(),
			Values:        map[string]string{stripeKey: "value"},
		}
		if _, err := server.SetSecrets(f.owner, request); err != nil {
			t.Fatal(err)
		}
		if _, err := server.DeleteSecrets(f.owner, &secretv1.DeleteSecretsRequest{
			EnvironmentId: environmentID.String(), Names: []string{stripeKey},
		}); err != nil {
			t.Fatal(err)
		}
	}
	auditServer := NewAuditServer(f.pool, f.queries)
	for _, environmentID := range []uuid.UUID{f.environmentID, stagingID} {
		response, err := auditServer.ListAudit(f.owner, &auditv1.ListAuditRequest{
			OrgId: f.orgID.String(), EnvironmentId: environmentID.String(),
			Actions: []string{audit.SecretSet, audit.SecretDeleted},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(response.GetRecords()) != 2 {
			t.Fatalf("secret records in %s = %v, want set and delete", environmentID, response.GetRecords())
		}
		for i, kind := range []string{audit.SecretDeleted, audit.SecretSet} {
			record := response.GetRecords()[i]
			if record.GetAction() != kind || record.GetEnvironmentId() != environmentID.String() {
				t.Fatalf("record = %v, want %s in %s", record, kind, environmentID)
			}
		}
	}
}

func TestSetSecretsStoresAnEmptyValue(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	provider := newTestKeyProvider(t, "k1")
	server := f.server(t, provider)

	first := f.set(t, server, map[string]string{stripeKey: ""})
	if len(first.GetVersions()) != 1 || first.GetVersions()[0].GetVersion() != 1 {
		t.Fatalf("empty set = %+v, want one name at version 1", first)
	}
	again := f.set(t, server, map[string]string{stripeKey: ""})
	if again.GetRevision() != first.GetRevision() {
		t.Fatalf("identical empty set revision = %d, want %d", again.GetRevision(), first.GetRevision())
	}

	rows, err := f.queries.ListSecretCiphertexts(t.Context(), genDb.ListSecretCiphertextsParams{
		EnvironmentID: f.environmentID, Names: []string{stripeKey},
	})
	if err != nil || len(rows) != 1 {
		t.Fatalf("ciphertexts = %v, %v, want the stored name", rows, err)
	}
	_, dek, err := environmentDEK(t.Context(), server.queries, server.provider, f.environmentID)
	if err != nil {
		t.Fatalf("environment dek: %v", err)
	}
	target := secretTarget{env: genDb.Environment{ID: f.environmentID, WorkspaceID: f.workspaceID}}
	plaintext, err := openSecret(dek, target, rows[0])
	if err != nil || len(plaintext) != 0 {
		t.Fatalf("stored value = %q, %v, want empty", plaintext, err)
	}
}

func TestSecretsOfAnEnvironmentInAnotherWorkspaceAreNotFound(t *testing.T) {
	t.Parallel()
	f := newSecretFixture(t)
	server := f.server(t, newTestKeyProvider(t, "k1"))
	other := f.environment(t, f.workspace(t, "warehouse"), "prod").String()
	ctx := f.workspaceTokenContext(t)
	_, err := server.SetSecrets(ctx, &secretv1.SetSecretsRequest{
		EnvironmentId: other, Values: map[string]string{"A": "1"},
	})
	if code := wireCode(err); code != connect.CodeNotFound {
		t.Fatalf("set: code = %v, want NotFound", code)
	}
	_, err = server.ListSecrets(ctx, &secretv1.ListSecretsRequest{EnvironmentId: other})
	if code := wireCode(err); code != connect.CodeNotFound {
		t.Fatalf("list: code = %v, want NotFound", code)
	}
	_, err = server.DeleteSecrets(ctx, &secretv1.DeleteSecretsRequest{EnvironmentId: other, Names: []string{"A"}})
	if code := wireCode(err); code != connect.CodeNotFound {
		t.Fatalf("delete: code = %v, want NotFound", code)
	}
	resources := NewResourceServer(
		f.pool,
		f.queries,
		testServiceDefaults(),
		testClusterSilentAfter,
		limits.Defaults(),
		nil,
		nil,
		nil,
		nil,
	)
	_, err = resources.ListResourceOutputs(ctx, &resourcev1.ListResourceOutputsRequest{EnvironmentId: other})
	if code := wireCode(err); code != connect.CodeNotFound {
		t.Fatalf("list resource outputs: code = %v, want NotFound", code)
	}
}

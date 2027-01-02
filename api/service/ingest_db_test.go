package service

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectinprocess"
	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	ingestv1 "github.com/team-loco/loco/gen/go/loco/ingest/v1"
	"github.com/team-loco/loco/gen/go/loco/ingest/v1/ingestv1connect"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
	"github.com/team-loco/loco/internal/ingesttoken"
	"github.com/team-loco/loco/internal/ingesttoken/ingesttest"
)

const (
	testIngestTokenLifetime = 10 * time.Minute
	testPlacementWindowAge  = time.Hour
	testCurrentIngestKey    = "v2"
	testPreviousIngestKey   = "v1"
)

var errTransitDown = errors.New("transit unavailable")

type testIngestSigner struct {
	signers []ingesttest.Signer
	down    bool
}

func (s *testIngestSigner) KeyID(ctx context.Context) (string, error) {
	if s.down {
		return "", errTransitDown
	}
	return s.signers[0].KeyID(ctx)
}

func (s *testIngestSigner) Sign(ctx context.Context, keyID string, input []byte) ([]byte, error) {
	return s.signers[0].Sign(ctx, keyID, input)
}

func (s *testIngestSigner) PublicKeys(context.Context) (map[string]ed25519.PublicKey, error) {
	if s.down {
		return nil, errTransitDown
	}
	keys := map[string]ed25519.PublicKey{}
	for _, key := range ingesttest.KeySet(s.signers).Keys {
		public, ok := key.Key.(ed25519.PublicKey)
		if !ok {
			return nil, errTransitDown
		}
		keys[key.KeyID] = public
	}
	return keys, nil
}

func newIngestKey(t *testing.T, id string) ingesttest.Signer {
	t.Helper()
	signer, err := ingesttest.NewSigner(id)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func newIngestServer(f *deployFixture, signer *testIngestSigner) *IngestServer {
	clusters := NewClusterAuthenticator(f.queries, testAgentConfig().AssertionMaxLifetime)
	return NewIngestServer(f.queries, clusters, signer, testIngestTokenLifetime, limits.Defaults())
}

func signingWith(keys ...ingesttest.Signer) *testIngestSigner {
	return &testIngestSigner{signers: keys}
}

func ingestClient(server *IngestServer) ingestv1connect.IngestServiceClient {
	rpcServer := connect.NewServer()
	ingestv1connect.RegisterIngestServiceHandler(rpcServer, server)
	transport := connectinprocess.New(rpcServer)
	return ingestv1connect.NewIngestServiceClient(connect.NewClient(transport))
}

func issueIngestToken(
	t *testing.T,
	client ingestv1connect.IngestServiceClient,
	assertion string,
) (*ingestv1.IssueTokenResponse, error) {
	t.Helper()
	ctx, info := connect.NewClientContext(t.Context())
	info.RequestHeader().Set("Authorization", "Bearer "+assertion)
	return client.IssueToken(ctx, &ingestv1.IssueTokenRequest{})
}

func placementWindows(
	t *testing.T,
	client ingestv1connect.IngestServiceClient,
	token string,
) ([]*ingestv1.PlacementWindow, error) {
	t.Helper()
	ctx, info := connect.NewClientContext(t.Context())
	info.RequestHeader().Set("Authorization", "Bearer "+token)
	resp, err := client.ListPlacementWindows(ctx, recentWindows())
	return resp.GetWindows(), err
}

// recentWindows asks for the windows open or closed within testPlacementWindowAge.
func recentWindows() *ingestv1.ListPlacementWindowsRequest {
	return &ingestv1.ListPlacementWindowsRequest{Since: timestamppb.New(time.Now().Add(-testPlacementWindowAge))}
}

func signedIngestToken(t *testing.T, key ingesttest.Signer, clusterID uuid.UUID, issuedAt time.Time) string {
	t.Helper()
	token, _, err := ingesttoken.Sign(t.Context(), key, clusterID.String(), issuedAt, testIngestTokenLifetime)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestIngestTokenExchange(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	key := newIngestKey(t, testCurrentIngestKey)
	client := ingestClient(newIngestServer(f, signingWith(key)))

	assertion := testAssertion(t, f.clusterID)
	before := time.Now()
	resp, err := issueIngestToken(t, client, assertion)
	after := time.Now()
	if err != nil {
		t.Fatal(err)
	}
	keySet := ingesttest.KeySet([]ingesttest.Signer{key})
	claims, err := ingesttoken.Verify(resp.GetToken(), keySet, time.Now())
	if err != nil {
		t.Fatalf("issued token does not verify: %v", err)
	}
	if claims.ClusterID != f.clusterID.String() {
		t.Fatalf("sub = %s, want %s", claims.ClusterID, f.clusterID)
	}
	expiry := resp.GetExpiresAt().AsTime()
	if expiry.Before(before.Add(testIngestTokenLifetime)) || expiry.After(after.Add(testIngestTokenLifetime)) {
		t.Fatalf("token expiry = %s, want between %s and %s", expiry,
			before.Add(testIngestTokenLifetime), after.Add(testIngestTokenLifetime))
	}

	_, err = issueIngestToken(t, client, assertion)
	requireCode(t, err, connect.CodeUnauthenticated, "replayed assertion")
	_, err = issueIngestToken(t, client, signAssertion(t, testClusterKey(f.otherCluster), f.clusterID))
	requireCode(t, err, connect.CodeUnauthenticated, "assertion signed by another cluster's key")

	for _, operation := range []clusterOperation{clusterPause, clusterRemove} {
		if _, opErr := manageCluster(systemAdminContext(t), f.pool, operation, f.clusterID, false); opErr != nil {
			t.Fatal(opErr)
		}
	}
	_, err = issueIngestToken(t, client, testAssertion(t, f.clusterID))
	requireCode(t, err, connect.CodeUnauthenticated, "removed cluster")

	down := ingestClient(newIngestServer(f, &testIngestSigner{signers: []ingesttest.Signer{key}, down: true}))
	_, err = issueIngestToken(t, down, testAssertion(t, f.otherCluster))
	requireCode(t, err, connect.CodeUnavailable, "signer unavailable")
}

func TestIngestJWKSPublishesCurrentAndPreviousKeys(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	previous := newIngestKey(t, testPreviousIngestKey)
	current := newIngestKey(t, testCurrentIngestKey)
	beforeRotation := ingestClient(newIngestServer(f, signingWith(previous)))
	rotatedServer := newIngestServer(f, signingWith(current, previous))
	rotated := ingestClient(rotatedServer)
	retired := ingestClient(newIngestServer(f, signingWith(current)))

	oldToken, err := issueIngestToken(t, beforeRotation, testAssertion(t, f.clusterID))
	if err != nil {
		t.Fatal(err)
	}
	newToken, err := issueIngestToken(t, rotated, testAssertion(t, f.clusterID))
	if err != nil {
		t.Fatal(err)
	}
	currentSet := ingesttest.KeySet([]ingesttest.Signer{current})
	newClaims, err := ingesttoken.Verify(newToken.GetToken(), currentSet, time.Now())
	if err != nil {
		t.Fatalf("token issued after rotation is not signed by the current key: %v", err)
	}
	if newClaims.ClusterID != f.clusterID.String() {
		t.Fatalf("sub = %s", newClaims.ClusterID)
	}
	if _, rotationErr := placementWindows(t, rotated, oldToken.GetToken()); rotationErr != nil {
		t.Fatalf("token from the previous key during rotation: %v", rotationErr)
	}
	_, err = placementWindows(t, retired, oldToken.GetToken())
	requireCode(t, err, connect.CodeUnauthenticated, "token from a retired key")

	recorder := httptest.NewRecorder()
	rotatedServer.JWKS(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, ingesttoken.JWKSPath, nil))
	var published jose.JSONWebKeySet
	if err := json.Unmarshal(recorder.Body.Bytes(), &published); err != nil {
		t.Fatalf("decode JWKS: %v", err)
	}
	if len(published.Keys) != 2 || len(published.Key(testCurrentIngestKey)) != 1 ||
		len(published.Key(testPreviousIngestKey)) != 1 {
		t.Fatalf("JWKS = %s", recorder.Body.String())
	}
	for _, key := range published.Keys {
		if !key.IsPublic() {
			t.Fatalf("JWKS publishes private key %s", key.KeyID)
		}
	}
	if _, err := ingesttoken.Verify(oldToken.GetToken(), published, time.Now()); err != nil {
		t.Fatalf("published JWKS does not verify the previous key's token: %v", err)
	}
}

func windowSummary(windows []*ingestv1.PlacementWindow) (open, closed int) {
	for _, window := range windows {
		if window.GetRemovedAt() == nil {
			open++
			continue
		}
		closed++
	}
	return open, closed
}

func TestPlacementWindowsFollowPlacements(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	key := newIngestKey(t, testCurrentIngestKey)
	client := ingestClient(newIngestServer(f, signingWith(key)))
	token := signedIngestToken(t, key, f.clusterID, time.Now())

	windows, err := placementWindows(t, client, token)
	if err != nil || len(windows) != 0 {
		t.Fatalf("windows before any placement = %v, %v", windows, err)
	}
	for range 2 {
		if _, deployErr := f.deploy(ctx, staticSpec); deployErr != nil {
			t.Fatal(deployErr)
		}
	}
	windows, err = placementWindows(t, client, token)
	if err != nil {
		t.Fatal(err)
	}
	if open, closed := windowSummary(windows); open != 1 || closed != 0 {
		t.Fatalf("after two deploys: %d open, %d closed windows, want one open", open, closed)
	}
	var wantWorkspace uuid.UUID
	row := f.pool.QueryRow(ctx, "SELECT workspace_id FROM resources WHERE id = $1", f.resourceID)
	if scanErr := row.Scan(&wantWorkspace); scanErr != nil {
		t.Fatal(scanErr)
	}
	if windows[0].GetWorkspaceId() != wantWorkspace.String() {
		t.Fatalf("window workspace = %s, want %s", windows[0].GetWorkspaceId(), wantWorkspace)
	}

	if removeErr := withTx(ctx, f.pool, func(qtx *genDb.Queries) error {
		return removePlacement(ctx, qtx, f.resourceID, f.envID, f.clusterID)
	}); removeErr != nil {
		t.Fatal(removeErr)
	}
	placement := f.placement(t, f.clusterID)
	applied := genDb.DeleteAppliedPlacementParams{
		ID: placement.ID, ClusterID: f.clusterID, DesiredRevision: placement.DesiredRevision,
	}
	if _, deleteErr := f.queries.DeleteAppliedPlacement(ctx, applied); deleteErr != nil {
		t.Fatal(deleteErr)
	}
	windows, err = placementWindows(t, client, token)
	if err != nil {
		t.Fatal(err)
	}
	if open, closed := windowSummary(windows); open != 0 || closed != 1 {
		t.Fatalf("after removal and deletion: %d open, %d closed windows, want one closed", open, closed)
	}
	removed := windows[0]
	if removed.GetRemovedAt().AsTime().Before(removed.GetPlacedAt().AsTime()) {
		t.Fatalf("window closes before it opens: %v", removed)
	}

	if _, deployErr := f.deploy(ctx, staticSpec); deployErr != nil {
		t.Fatal(deployErr)
	}
	windows, err = placementWindows(t, client, token)
	if err != nil {
		t.Fatal(err)
	}
	if open, closed := windowSummary(windows); open != 1 || closed != 1 {
		t.Fatalf("after placing again: %d open, %d closed windows", open, closed)
	}

	otherWindows, err := placementWindows(t, client, signedIngestToken(t, key, f.otherCluster, time.Now()))
	if err != nil || len(otherWindows) != 0 {
		t.Fatalf("other cluster windows = %v, %v, want none", otherWindows, err)
	}

	expired := signedIngestToken(t, key, f.clusterID, time.Now().Add(-time.Hour))
	_, err = placementWindows(t, client, expired)
	requireCode(t, err, connect.CodeUnauthenticated, "expired ingest token")
	_, err = placementWindows(t, client, testAssertion(t, f.clusterID))
	requireCode(t, err, connect.CodeUnauthenticated, "cluster assertion instead of an ingest token")

	if _, removeErr := f.pool.Exec(
		ctx,
		"UPDATE clusters SET removed_at = NOW() WHERE id = $1",
		f.clusterID,
	); removeErr != nil {
		t.Fatal(removeErr)
	}
	_, err = placementWindows(t, client, token)
	requireCode(t, err, connect.CodePermissionDenied, "removed cluster")
}

func TestPlacementWindowsListTheResourcesOfPlacedWorkspaces(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	key := newIngestKey(t, testCurrentIngestKey)
	client := ingestClient(newIngestServer(f, signingWith(key)))
	request, info := connect.NewClientContext(ctx)
	info.RequestHeader().Set("Authorization", "Bearer "+signedIngestToken(t, key, f.clusterID, time.Now()))
	if _, err := f.deploy(ctx, staticSpec); err != nil {
		t.Fatal(err)
	}
	resp, err := client.ListPlacementWindows(request, recentWindows())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{f.resourceID.String(): f.workspaceID(t).String()}
	if !maps.Equal(resp.GetResourceWorkspaces(), want) {
		t.Fatalf("resource workspaces = %v, want %v", resp.GetResourceWorkspaces(), want)
	}

	if deleteErr := withTx(ctx, f.pool, func(qtx *genDb.Queries) error {
		if removeErr := removeResourcePlacements(ctx, qtx, f.resourceID); removeErr != nil {
			return removeErr
		}
		return qtx.DeleteResource(ctx, f.resourceID)
	}); deleteErr != nil {
		t.Fatal(deleteErr)
	}
	resp, err = client.ListPlacementWindows(request, recentWindows())
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.GetWindows()) != 1 || len(resp.GetResourceWorkspaces()) != 0 {
		t.Fatalf("after deleting the resource: windows %v, resources %v, want its closed window and no resources",
			resp.GetWindows(), resp.GetResourceWorkspaces())
	}
}

func TestPlacementWindowsAnswerUnchangedForAMatchingFingerprint(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	key := newIngestKey(t, testCurrentIngestKey)
	server := newIngestServer(f, signingWith(key))
	client := ingestClient(server)
	ctx, info := connect.NewClientContext(t.Context())
	info.RequestHeader().Set("Authorization", "Bearer "+signedIngestToken(t, key, f.clusterID, time.Now()))
	if _, err := f.deploy(ctx, staticSpec); err != nil {
		t.Fatal(err)
	}
	var held []byte
	list := func(age time.Duration) *ingestv1.ListPlacementWindowsResponse {
		t.Helper()
		resp, err := client.ListPlacementWindows(ctx, &ingestv1.ListPlacementWindowsRequest{
			Since: timestamppb.New(time.Now().Add(-age)), Fingerprint: held,
		})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	requireChanged := func(change string, age time.Duration) {
		t.Helper()
		resp := list(age)
		if resp.GetUnchanged() || len(resp.GetFingerprint()) == 0 || resp.GetRetention() == nil {
			t.Fatalf("after %s: %v, want the whole answer", change, resp)
		}
		held = resp.GetFingerprint()
		unchanged := &ingestv1.ListPlacementWindowsResponse{Unchanged: true}
		if resp = list(age - time.Millisecond); !proto.Equal(resp, unchanged) {
			t.Fatalf("asking again after %s: %v, want %v", change, resp, unchanged)
		}
	}
	requireChanged("the first call", time.Hour)

	other := f.tenant.workspace(t, "other")
	now := time.Now()
	if _, err := f.pool.Exec(ctx, `
INSERT INTO placement_windows (environment_id, resource_id, cluster_id, workspace_id, placed_at, removed_at)
VALUES (uuidv7(), $1, $2, $3, $4, $5)`,
		uuid.New(), f.clusterID, other, now.Add(-time.Hour), now.Add(-30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	requireChanged("a new window", time.Hour)
	requireChanged("the closed window left the range", 20*time.Minute)
	if _, err := f.pool.Exec(
		ctx,
		"UPDATE placement_windows SET removed_at = NOW() WHERE cluster_id = $1 AND removed_at IS NULL",
		f.clusterID,
	); err != nil {
		t.Fatal(err)
	}
	requireChanged("a window closed", 20*time.Minute)
	server.counts = limits.Defaults()
	server.counts.LogRetentionDays = 3
	requireChanged("the install retention changed", 20*time.Minute)
}

func TestIngestKeysUnavailableWhileTheSignerIs(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	key := newIngestKey(t, testCurrentIngestKey)
	signer := signingWith(key)
	server := newIngestServer(f, signer)
	token := signedIngestToken(t, key, f.clusterID, time.Now())
	signer.down = true
	_, err := placementWindows(t, ingestClient(server), token)
	requireCode(t, err, connect.CodeUnavailable, "windows while the signer is unavailable")
	recorder := httptest.NewRecorder()
	server.JWKS(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, ingesttoken.JWKSPath, nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("JWKS while the signer is unavailable = %d", recorder.Code)
	}
}

func TestPlacementWindowsCarryTheInstallRetention(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatal(err)
	}
	f.setLimit(t, limits.LogRetentionDays, 7)
	key := newIngestKey(t, testCurrentIngestKey)
	client := ingestClient(newIngestServer(f, signingWith(key)))
	ctx, info := connect.NewClientContext(t.Context())
	info.RequestHeader().Set("Authorization", "Bearer "+signedIngestToken(t, key, f.clusterID, time.Now()))

	resp, err := client.ListPlacementWindows(ctx, recentWindows())
	if err != nil {
		t.Fatal(err)
	}

	defaults := limits.Defaults()
	want := &ingestv1.Retention{
		LogDays:    limits.LogRetentionDays.Value(defaults),
		TraceDays:  limits.TraceRetentionDays.Value(defaults),
		MetricDays: limits.MetricRetentionDays.Value(defaults),
	}
	if len(resp.GetWindows()) != 1 || !proto.Equal(resp.GetRetention(), want) {
		t.Fatalf("response = %v, want one window and retention %v", resp, want)
	}
}

func TestGetRetentionReturnsEachWorkspacesRetention(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.setLimit(t, limits.MetricRetentionDays, 40)
	first := f.workspaceID(t)
	second := f.tenant.workspace(t, "second")
	workspaces := NewWorkspaceServer(f.pool, f.queries, limits.Defaults(), nil)
	if _, err := workspaces.UpdateWorkspace(f.workspaceWriter(t, first), &workspacev1.UpdateWorkspaceRequest{
		WorkspaceId: first.String(), LogRetentionDays: new(int32(7)),
	}); err != nil {
		t.Fatal(err)
	}
	key := newIngestKey(t, testCurrentIngestKey)
	client := ingestClient(newIngestServer(f, signingWith(key)))
	request := &ingestv1.GetRetentionRequest{WorkspaceIds: []string{first.String(), second.String(), uuid.NewString()}}

	_, err := client.GetRetention(t.Context(), request)
	requireCode(t, err, connect.CodeUnauthenticated, "retention without an ingest token")
	ctx, info := connect.NewClientContext(t.Context())
	info.RequestHeader().Set("Authorization", "Bearer "+signedIngestToken(t, key, f.clusterID, time.Now()))
	resp, err := client.GetRetention(ctx, request)
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]*ingestv1.Retention{
		first.String():  {LogDays: 7, TraceDays: installRetentionDays, MetricDays: 40},
		second.String(): {LogDays: installRetentionDays, TraceDays: installRetentionDays, MetricDays: 40},
	}
	got := resp.GetRetention()
	if len(got) != len(want) {
		t.Fatalf("retention = %v, want %v", got, want)
	}
	for id, days := range want {
		if !proto.Equal(got[id], days) {
			t.Errorf("workspace %s keeps %v, want %v", id, got[id], days)
		}
	}
}

func TestPlacementWindowsMergeTheWindowsOpenOrClosedSince(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	first := f.workspaceID(t)
	second := f.tenant.workspace(t, "second")
	now := time.Now().Truncate(time.Second)
	keep := testPlacementWindowAge
	open := time.Time{}
	insert := func(cluster, workspace uuid.UUID, placed, removed time.Time) {
		t.Helper()
		var removedAt *time.Time
		if !removed.IsZero() {
			removedAt = &removed
		}
		if _, err := f.pool.Exec(t.Context(), `
INSERT INTO placement_windows (environment_id, resource_id, cluster_id, workspace_id, placed_at, removed_at)
VALUES (uuidv7(), $1, $2, $3, $4, $5)`, uuid.New(), cluster, workspace, placed, removedAt); err != nil {
			t.Fatal(err)
		}
	}
	insert(f.clusterID, first, now.Add(-3*time.Hour), open)
	insert(f.clusterID, first, now.Add(-2*time.Hour), now.Add(-30*time.Minute))
	insert(f.clusterID, first, now.Add(-10*keep), now.Add(-2*keep))
	insert(f.otherCluster, first, now.Add(-4*time.Hour), open)
	insert(f.clusterID, second, now.Add(-5*keep), now.Add(-4*keep))
	insert(f.clusterID, second, now.Add(-keep-time.Hour), now.Add(-keep+time.Minute))
	insert(f.clusterID, second, now.Add(-50*time.Minute), now.Add(-40*time.Minute))
	insert(f.clusterID, second, now.Add(-45*time.Minute), now.Add(-20*time.Minute))
	insert(f.clusterID, second, now.Add(-10*time.Minute), open)

	key := newIngestKey(t, testCurrentIngestKey)
	client := ingestClient(newIngestServer(f, signingWith(key)))
	ctx, info := connect.NewClientContext(t.Context())
	info.RequestHeader().Set("Authorization", "Bearer "+signedIngestToken(t, key, f.clusterID, time.Now()))
	_, err := client.ListPlacementWindows(ctx, &ingestv1.ListPlacementWindowsRequest{})
	requireCode(t, err, connect.CodeInvalidArgument, "windows without since")
	since := &ingestv1.ListPlacementWindowsRequest{Since: timestamppb.New(now.Add(-keep))}
	resp, err := client.ListPlacementWindows(ctx, since)
	if err != nil {
		t.Fatal(err)
	}

	window := func(workspace uuid.UUID, placed, removed time.Time) *ingestv1.PlacementWindow {
		w := &ingestv1.PlacementWindow{WorkspaceId: workspace.String(), PlacedAt: timestamppb.New(placed)}
		if !removed.IsZero() {
			w.RemovedAt = timestamppb.New(removed)
		}
		return w
	}
	want := &ingestv1.ListPlacementWindowsResponse{
		Windows: []*ingestv1.PlacementWindow{
			window(first, now.Add(-3*time.Hour), open),
			window(second, now.Add(-keep-time.Hour), now.Add(-keep+time.Minute)),
			window(second, now.Add(-50*time.Minute), now.Add(-20*time.Minute)),
			window(second, now.Add(-10*time.Minute), open),
		},
		Retention:          resp.GetRetention(),
		ResourceWorkspaces: map[string]string{f.resourceID.String(): first.String()},
		Fingerprint:        resp.GetFingerprint(),
	}
	if !proto.Equal(resp, want) {
		t.Fatalf("response = %v\nwant %v", resp, want)
	}
}

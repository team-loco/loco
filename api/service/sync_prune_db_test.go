package service

import (
	"slices"
	"testing"

	"buf.build/go/protovalidate"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
)

func recordingSession(f *deployFixture) (*syncSession, *[]*agentv1.SyncResponse) {
	sent := &[]*agentv1.SyncResponse{}
	session := newSyncSession(f.agentServer(), f.clusterID, func(msg *agentv1.SyncResponse) error {
		*sent = append(*sent, msg)
		return nil
	})
	return session, sent
}

// lastPrune returns the last prune and its index in sent.
func lastPrune(t *testing.T, sent []*agentv1.SyncResponse) (*agentv1.Prune, int) {
	t.Helper()
	for i, msg := range slices.Backward(sent) {
		if prune := msg.GetPrune(); prune != nil {
			return prune, i
		}
	}
	t.Fatalf("sent %v, want a prune", sent)
	return nil, 0
}

// prunedEnvironments reports the environments empty and returns the ones the API tells the cluster to delete.
func prunedEnvironments(t *testing.T, f *deployFixture, environments ...uuid.UUID) []string {
	t.Helper()
	empty := &agentv1.EmptyEnvironments{}
	for _, id := range environments {
		empty.EnvironmentIds = append(empty.EnvironmentIds, id.String())
	}
	session, sent := recordingSession(f)
	if err := session.handleNow(t.Context(), &agentv1.SyncRequest{
		Message: &agentv1.SyncRequest_EmptyEnvironments{EmptyEnvironments: empty},
	}); err != nil {
		t.Fatal(err)
	}
	if len(*sent) == 0 {
		return nil
	}
	prune, _ := lastPrune(t, *sent)
	if len(*sent) != 1 || len(prune.GetEnvironmentIds()) == 0 {
		t.Fatalf("sent %v, want one prune that names environments, or nothing", *sent)
	}
	return prune.GetEnvironmentIds()
}

func TestEmptyEnvironmentsArePrunedAfterThePlacementGrace(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	staging := f.addStagingEnvironment(t)
	if _, err := f.deploy(ctx, staticSpec); err != nil {
		t.Fatal(err)
	}
	place := func(clusterID uuid.UUID) {
		t.Helper()
		if err := withTx(ctx, f.pool, func(qtx *genDb.Queries) error {
			return placePlacement(ctx, qtx, genDb.UpsertPlacementParams{
				ResourceID: f.resourceID, EnvironmentID: staging, ClusterID: clusterID,
				Region: testRegion, DesiredSpec: []byte(`{"app_spec":{}}`), SecretEnv: map[string]string{},
			})
		}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want ...string) {
		t.Helper()
		if got := prunedEnvironments(t, f, f.envID, staging); !slices.Equal(got, want) {
			t.Fatalf("pruned environments = %v, want %v", got, want)
		}
	}
	place(f.clusterID)
	check()
	if err := withTx(ctx, f.pool, func(qtx *genDb.Queries) error {
		return removePlacement(ctx, qtx, f.resourceID, staging, f.clusterID)
	}); err != nil {
		t.Fatal(err)
	}
	placement := f.placementIn(t, staging, f.clusterID)
	if _, err := f.queries.DeleteAppliedPlacement(ctx, genDb.DeleteAppliedPlacementParams{
		ID: placement.ID, ClusterID: f.clusterID, DesiredRevision: placement.DesiredRevision,
	}); err != nil {
		t.Fatal(err)
	}
	check()
	if _, err := f.pool.Exec(ctx, `UPDATE placement_windows
SET placed_at = NOW() - interval '1 day', removed_at = NOW() - interval '2 hours'
WHERE environment_id = $1 AND cluster_id = $2`, staging, f.clusterID); err != nil {
		t.Fatal(err)
	}
	check(staging.String())
	// A placement on another cluster does not keep this cluster's namespace.
	if err := f.queries.OpenPlacementWindow(ctx, genDb.OpenPlacementWindowParams{
		ResourceID: f.resourceID, EnvironmentID: staging, ClusterID: f.otherCluster,
	}); err != nil {
		t.Fatal(err)
	}
	check(staging.String())
	place(f.clusterID)
	check()
	// Windows survive the environment's deletion for telemetry access.
	admin := reqctx.WithPrincipal(ctx, reqctx.Principal{UserID: f.userID, Scopes: f.adminScopes(t)})
	server := NewEnvironmentServer(f.pool, f.queries, testKeys("k1"), limits.Defaults(), nil, nil)
	_, err := server.DeleteEnvironment(admin, &environmentv1.DeleteEnvironmentRequest{EnvironmentId: staging.String()})
	if err != nil {
		t.Fatal(err)
	}
	check(staging.String())
}

func TestTheEmptyEnvironmentOfADeletedWorkspaceIsPrunedAtOnce(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	if _, err := f.deploy(ctx, staticSpec); err != nil {
		t.Fatal(err)
	}
	workspaceID := f.workspaceID(t)
	admin := reqctx.WithPrincipal(ctx, reqctx.Principal{Scopes: []genDb.EntityScope{
		{EntityType: genDb.EntityTypeWorkspace, EntityID: workspaceID, Scope: genDb.ScopeAdmin},
	}})
	_, err := NewWorkspaceServer(f.pool, f.queries, limits.Defaults(), nil).DeleteWorkspace(
		admin,
		&workspacev1.DeleteWorkspaceRequest{WorkspaceId: workspaceID.String(), ConfirmDeleteApps: true},
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := prunedEnvironments(t, f, f.envID); !slices.Equal(got, []string{f.envID.String()}) {
		t.Fatalf("pruned environments = %v, want the deleted workspace's %s", got, f.envID)
	}
}

func TestEmptyEnvironmentsAreNotPrunedWhenTheQueryFails(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	closed, err := pgxpool.NewWithConfig(t.Context(), f.pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	session, sent := recordingSession(f)
	session.server.queries = genDb.New(closed)
	empty := &agentv1.EmptyEnvironments{EnvironmentIds: []string{f.envID.String()}}
	if err := session.pruneEnvironments(t.Context(), empty); err == nil {
		t.Fatal("a failed query returned nil")
	}
	if len(*sent) != 0 {
		t.Fatalf("a failed query sent %v", *sent)
	}
}

func TestInventoryIsNotAnsweredWithoutSomethingToPrune(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	session, sent := recordingSession(f)
	if err := session.reconcileInventory(t.Context(), &agentv1.Inventory{}); err != nil {
		t.Fatal(err)
	}
	if len(*sent) != 0 {
		t.Fatalf("sent %v, want nothing", *sent)
	}
}

func TestPlacementPrunesAreBounded(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	session, sent := recordingSession(f)
	ids := make([]string, pruneChunkEntries+1)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	if err := session.prunePlacements(unlistedPlacements{orphans: ids, failedDeletes: ids[:1]}); err != nil {
		t.Fatal(err)
	}
	var orphans, failedDeletes []string
	for _, msg := range *sent {
		if err := protovalidate.Validate(msg); err != nil {
			t.Fatal(err)
		}
		failedDeletes = append(failedDeletes, msg.GetPrune().GetFailedDeletePlacementIds()...)
		orphans = append(orphans, msg.GetPrune().GetOrphanPlacementIds()...)
	}
	if len(*sent) != 2 || !slices.Equal(orphans, ids) {
		t.Fatalf("sent %d messages with %d orphans, want two with every orphan", len(*sent), len(orphans))
	}
	if !slices.Equal(failedDeletes, ids[:1]) {
		t.Fatalf("sent failed deletes %v, want %v once", failedDeletes, ids[:1])
	}
}

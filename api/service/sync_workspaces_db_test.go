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

func TestKeptWorkspacesFollowThePlacementGrace(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	workspaceID := f.workspaceID(t).String()
	if err := f.queries.OpenPlacementWindow(ctx, genDb.OpenPlacementWindowParams{EnvironmentID: f.envID,
		ClusterID: f.clusterID, ResourceID: f.resourceID,
	}); err != nil {
		t.Fatal(err)
	}
	session, sent := recordingSession(f)
	kept := func(want bool) {
		t.Helper()
		*sent = nil
		if err := session.reconcileInventory(ctx, &agentv1.Inventory{}); err != nil {
			t.Fatal(err)
		}
		if len(*sent) != 1 || (*sent)[0].GetKeepWorkspaces() == nil {
			t.Fatalf("sent %v, want one kept-workspaces message", *sent)
		}
		ids, _ := lastKeptWorkspaces(t, *sent)
		if slices.Contains(ids, workspaceID) != want {
			t.Fatalf("kept workspaces %v, want the workspace kept %v", ids, want)
		}
	}
	kept(true)
	removeWindow := func(removedAgo string) {
		t.Helper()
		const update = "UPDATE placement_windows " +
			"SET placed_at = NOW() - interval '1 day', removed_at = NOW() - $2::interval WHERE cluster_id = $1"
		if _, err := f.pool.Exec(ctx, update, f.clusterID, removedAgo); err != nil {
			t.Fatal(err)
		}
	}
	removeWindow("1 minute")
	kept(true)
	removeWindow("2 hours")
	kept(false)
}

func TestKeptWorkspacesLeaveOutADeletedWorkspace(t *testing.T) {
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
	session, sent := recordingSession(f)
	if err := session.sendKeptWorkspaces(ctx, unlistedPlacements{}); err != nil {
		t.Fatal(err)
	}
	if ids, _ := lastKeptWorkspaces(t, *sent); len(ids) != 0 {
		t.Fatalf("kept workspaces %v after the workspace was deleted, want none", ids)
	}
}

func TestKeptWorkspacesAreNotSentWhenTheQueryFails(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	closed, err := pgxpool.NewWithConfig(t.Context(), f.pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	session, sent := recordingSession(f)
	session.server.db = closed
	session.server.queries = genDb.New(closed)
	if err := session.sendKeptWorkspaces(t.Context(), unlistedPlacements{}); err == nil {
		t.Fatal("a failed workspace query returned nil")
	}
	if len(*sent) != 0 {
		t.Fatalf("a failed workspace query sent %v", *sent)
	}
}

func TestKeptWorkspacesFollowTheInventorysApplies(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	if _, err := f.deploy(ctx, staticSpec); err != nil {
		t.Fatal(err)
	}
	session, sent := recordingSession(f)
	if err := session.reconcileInventory(ctx, &agentv1.Inventory{}); err != nil {
		t.Fatal(err)
	}
	ids, at := lastKeptWorkspaces(t, *sent)
	applied := slices.IndexFunc(*sent, func(msg *agentv1.SyncResponse) bool { return msg.GetApply() != nil })
	if applied < 0 || applied > at {
		t.Fatalf("sent %v, want the placement's Apply before the kept workspaces", *sent)
	}
	if !slices.Contains(ids, f.workspaceID(t).String()) {
		t.Fatalf("kept workspaces %v leave out the workspace of an Apply already sent", ids)
	}
}

func recordingSession(f *deployFixture) (*syncSession, *[]*agentv1.SyncResponse) {
	sent := &[]*agentv1.SyncResponse{}
	session := newSyncSession(f.agentServer(), f.clusterID, func(msg *agentv1.SyncResponse) error {
		*sent = append(*sent, msg)
		return nil
	})
	return session, sent
}

// lastKeptWorkspaces returns the workspace IDs of the last kept-workspaces message and its index in sent.
func lastKeptWorkspaces(t *testing.T, sent []*agentv1.SyncResponse) ([]string, int) {
	t.Helper()
	for i, msg := range slices.Backward(sent) {
		if kept := msg.GetKeepWorkspaces(); kept != nil {
			ids := make([]string, 0, len(kept.GetEnvironments()))
			for _, environment := range kept.GetEnvironments() {
				ids = append(ids, environment.GetWorkspaceId())
			}
			return ids, i
		}
	}
	t.Fatalf("sent %v, want a kept-workspaces message", sent)
	return nil, 0
}

func TestKeptEnvironmentsFollowClusterPlacementGrace(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	staging := f.addStagingEnvironment(t)
	if _, err := f.deploy(ctx, staticSpec); err != nil {
		t.Fatal(err)
	}
	if err := withTx(ctx, f.pool, func(qtx *genDb.Queries) error {
		return placePlacement(ctx, qtx, genDb.UpsertPlacementParams{
			ResourceID: f.resourceID, EnvironmentID: staging, ClusterID: f.clusterID,
			Region: testRegion, DesiredSpec: []byte(`{"app_spec":{}}`), SecretEnv: map[string]string{},
		})
	}); err != nil {
		t.Fatal(err)
	}
	session, sent := recordingSession(f)
	check := func(want ...string) {
		t.Helper()
		*sent = nil
		if err := session.sendKeptWorkspaces(ctx, unlistedPlacements{}); err != nil {
			t.Fatal(err)
		}
		environments := (*sent)[0].GetKeepWorkspaces().GetEnvironments()
		got := make([]string, 0, len(environments))
		for _, environment := range environments {
			if environment.GetWorkspaceId() != f.workspaceID(t).String() {
				t.Fatalf("kept environment = %v, want the fixture workspace", environment)
			}
			got = append(got, environment.GetEnvironmentId())
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("kept environments = %v, want %v", got, want)
		}
	}
	check(f.envID.String(), staging.String())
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
	check(f.envID.String(), staging.String())
	if _, err := f.pool.Exec(ctx, `UPDATE placement_windows
SET placed_at = NOW() - interval '1 day', removed_at = NOW() - interval '2 hours'
WHERE environment_id = $1 AND cluster_id = $2`, staging, f.clusterID); err != nil {
		t.Fatal(err)
	}
	check(f.envID.String())
	if err := f.queries.OpenPlacementWindow(ctx, genDb.OpenPlacementWindowParams{
		ResourceID: f.resourceID, EnvironmentID: staging, ClusterID: f.otherCluster,
	}); err != nil {
		t.Fatal(err)
	}
	check(f.envID.String())
	if err := f.queries.OpenPlacementWindow(ctx, genDb.OpenPlacementWindowParams{
		ResourceID: f.resourceID, EnvironmentID: staging, ClusterID: f.clusterID,
	}); err != nil {
		t.Fatal(err)
	}
	check(f.envID.String(), staging.String())
	// Historical windows survive deletion for telemetry access.
	admin := reqctx.WithPrincipal(ctx, reqctx.Principal{UserID: f.userID, Scopes: f.adminScopes(t)})
	server := NewEnvironmentServer(f.pool, f.queries, testKeys("k1"), limits.Defaults(), nil, nil)
	_, err := server.DeleteEnvironment(admin, &environmentv1.DeleteEnvironmentRequest{EnvironmentId: staging.String()})
	if err != nil {
		t.Fatal(err)
	}
	check(f.envID.String())
}

func TestKeptWorkspacesBoundsOrphanChunks(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	session, sent := recordingSession(f)
	ids := make([]string, orphanPlacementChunkEntries+1)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	if err := session.sendKeptWorkspaces(
		t.Context(), unlistedPlacements{orphans: ids, failedDeletes: ids[:1]},
	); err != nil {
		t.Fatal(err)
	}
	var got, failedDeletes []string
	for _, msg := range *sent {
		if err := protovalidate.Validate(msg); err != nil {
			t.Fatal(err)
		}
		failedDeletes = append(failedDeletes, msg.GetKeepWorkspaces().GetFailedDeletePlacementIds()...)
		got = append(got, msg.GetKeepWorkspaces().GetOrphanPlacementIds()...)
	}
	if len(*sent) != 2 || !slices.Equal(got, ids) {
		t.Fatalf("sent %d messages containing %d IDs, want two messages containing every orphan", len(*sent), len(got))
	}
	if !slices.Equal(failedDeletes, ids[:1]) {
		t.Fatalf("sent failed deletes %v, want %v once", failedDeletes, ids[:1])
	}
	if err := protovalidate.Validate(&agentv1.KeepWorkspaces{OrphanPlacementIds: ids}); err == nil {
		t.Fatal("oversized orphan list passed validation")
	}
}

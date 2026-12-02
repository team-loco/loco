package service

import (
	"slices"
	"testing"

	"github.com/google/uuid"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
)

const environmentClusterDeparture = "environment-cluster"

func TestApplicationDeletionEntryPointsRetainPlacementUntilReport(t *testing.T) {
	for _, entry := range []string{
		"delete-resource", "delete-workspace", "delete-environment", "delete-organization",
		"workspace-cluster", environmentClusterDeparture,
	} {
		t.Run(entry, func(t *testing.T) {
			f := newDeployFixture(t)
			ctx := f.tenant.owner(t)
			workspaceID := f.workspaceID(t)
			if _, err := f.deploy(ctx, staticSpec); err != nil {
				t.Fatal(err)
			}
			original := f.placement(t, f.clusterID)
			deleteResource := func() {
				t.Helper()
				server := NewResourceServer(
					f.pool,
					f.queries,
					testServiceDefaults(),
					testClusterSilentAfter,
					limits.Defaults(),
					nil,
					nil,
				)
				if _, err := server.DeleteResource(
					ctx,
					&resourcev1.DeleteResourceRequest{ResourceId: f.resourceID.String()},
				); err != nil {
					t.Fatal(err)
				}
			}
			switch entry {
			case "delete-resource":
				deleteResource()
			case "delete-workspace":
				if err := deleteFixtureWorkspace(t, f, true); err != nil {
					t.Fatal(err)
				}
			case "delete-environment":
				deleteResource()
				server := NewEnvironmentServer(f.pool, f.queries, limits.Defaults())
				if _, err := server.DeleteEnvironment(
					ctx,
					&environmentv1.DeleteEnvironmentRequest{EnvironmentId: f.envID.String()},
				); err != nil {
					t.Fatal(err)
				}
			case "delete-organization":
				deleteResource()
				workspace, err := f.queries.GetWorkspaceByIDQuery(ctx, workspaceID)
				if err != nil {
					t.Fatal(err)
				}
				server := NewOrgServer(f.pool, f.queries, InvitationConfig{}, limits.Defaults(), nil)
				if _, err := server.DeleteOrg(
					ctx,
					&orgv1.DeleteOrgRequest{OrgId: workspace.OrgID.String()},
				); err != nil {
					t.Fatal(err)
				}
			case "workspace-cluster", environmentClusterDeparture:
				if entry == environmentClusterDeparture {
					staging := f.addStagingEnvironment(t)
					if err := withTx(ctx, f.pool, func(qtx *genDb.Queries) error {
						return placeApplication(ctx, qtx, genDb.UpsertPlacementParams{
							ResourceID: f.resourceID, EnvironmentID: staging, ClusterID: f.clusterID,
							Region: testRegion, DesiredSpec: []byte(`{"app_spec":{}}`), SecretEnv: map[string]string{},
						})
					}); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := f.deployTo(ctx, f.otherCluster, staticSpec); err != nil {
					t.Fatal(err)
				}
			}
			retired := f.placement(t, f.clusterID)
			if !retired.DesiredDeleted || retired.DesiredSpec != nil ||
				retired.DesiredRevision <= original.DesiredRevision {
				t.Fatalf("placement after %s = %+v, want desired absence", entry, retired)
			}
			session, sent := recordingSession(f)
			orphan := uuid.NewString()
			if err := session.reconcileInventory(ctx, &agentv1.Inventory{Entries: []*agentv1.InventoryEntry{
				{PlacementId: retired.ID.String(), Revision: original.DesiredRevision},
				{PlacementId: orphan, Revision: 1},
			}}); err != nil {
				t.Fatal(err)
			}
			deletion := slices.IndexFunc(*sent, func(msg *agentv1.SyncResponse) bool {
				return msg.GetDelete().GetPlacementId() == retired.ID.String()
			})
			_, prune := lastKeptWorkspaces(t, *sent)
			if deletion < 0 || deletion >= prune {
				t.Fatalf("messages = %v, want placement Delete before namespace pruning", *sent)
			}
			orphans := (*sent)[prune].GetKeepWorkspaces().GetOrphanPlacementIds()
			if !slices.Equal(orphans, []string{orphan}) {
				t.Fatalf("orphan placements = %v, want only %s", orphans, orphan)
			}
			f.agentServer().recordApplied(ctx, f.clusterID, &agentv1.Applied{
				PlacementId: retired.ID.String(),
				Revision:    retired.DesiredRevision,
				Error:       "cleanup pending",
				Retrying:    true,
			})
			if got := f.placement(t, f.clusterID); !got.DesiredDeleted {
				t.Fatal("cleanup retry lost its tombstone")
			}
			f.agentServer().recordApplied(ctx, f.clusterID, &agentv1.Applied{
				PlacementId: retired.ID.String(), Revision: retired.DesiredRevision,
			})
			var count int
			if err := f.pool.QueryRow(ctx, "SELECT count(*) FROM placements WHERE id=$1", retired.ID).
				Scan(&count); err != nil ||
				count != 0 {
				t.Fatalf("placements after cleanup report = %d, %v", count, err)
			}
			t.Logf(
				"%s: desired deletion revision %d; Delete precedes prune; only unknown ID is orphaned; "+
					"tombstone survives cleanup retry and is removed on success",
				entry,
				retired.DesiredRevision,
			)
		})
	}
}

func TestInventoryProtectsHeldPlacementsFromOrphanPruning(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	if _, err := f.deploy(ctx, staticSpec); err != nil {
		t.Fatal(err)
	}
	placement := f.placement(t, f.clusterID)
	for _, failed := range []bool{false, true} {
		if _, err := f.pool.Exec(
			ctx,
			`UPDATE placements SET apply_failed=$2, retry_after=NOW()+interval '1 hour' WHERE id=$1`,
			placement.ID,
			failed,
		); err != nil {
			t.Fatal(err)
		}
		session, sent := recordingSession(f)
		orphan := uuid.NewString()
		settle, err := session.applyInventoryChunk(ctx, &agentv1.Inventory{Entries: []*agentv1.InventoryEntry{
			{PlacementId: placement.ID.String(), Revision: placement.DesiredRevision},
			{PlacementId: orphan, Revision: 1},
			{PlacementId: "not-a-placement-uuid", Revision: 1},
		}})
		if err != nil || settle != nil || len(*sent) != 0 {
			t.Fatalf("partial inventory: settle present=%v, sent=%v, error=%v", settle != nil, *sent, err)
		}
		settle, err = session.applyInventoryChunk(ctx, &agentv1.Inventory{Complete: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := settle(ctx); err != nil {
			t.Fatal(err)
		}
		_, prune := lastKeptWorkspaces(t, *sent)
		if got := (*sent)[prune].GetKeepWorkspaces().GetOrphanPlacementIds(); !slices.Equal(got, []string{orphan}) {
			t.Fatalf("orphans with apply_failed=%v = %v, want %s", failed, got, orphan)
		}
	}
}

func TestPruningIncludesFailedDeletionAfterParentDeletion(t *testing.T) {
	for _, parent := range []string{"environment-parent", "workspace-parent"} {
		t.Run(parent, func(t *testing.T) {
			f := newDeployFixture(t)
			ctx := f.tenant.owner(t)
			workspaceID := f.workspaceID(t)
			if _, err := f.deploy(ctx, staticSpec); err != nil {
				t.Fatal(err)
			}
			resources := NewResourceServer(
				f.pool,
				f.queries,
				testServiceDefaults(),
				testClusterSilentAfter,
				limits.Defaults(),
				nil,
				nil,
			)
			if _, err := resources.DeleteResource(
				ctx,
				&resourcev1.DeleteResourceRequest{ResourceId: f.resourceID.String()},
			); err != nil {
				t.Fatal(err)
			}
			retired := f.placement(t, f.clusterID)
			server := f.agentServer()
			for range server.config.ApplyAttempts {
				f.expireRetry(t)
				server.recordApplied(ctx, f.clusterID, &agentv1.Applied{
					PlacementId: retired.ID.String(), Revision: retired.DesiredRevision, Error: "cleanup failed",
				})
			}
			if got := f.placement(t, f.clusterID); !got.ApplyFailed {
				t.Fatal("Delete has not exhausted its attempts")
			}
			switch parent {
			case "environment-parent":
				_, err := NewEnvironmentServer(f.pool, f.queries, limits.Defaults()).DeleteEnvironment(
					ctx, &environmentv1.DeleteEnvironmentRequest{EnvironmentId: f.envID.String()},
				)
				if err != nil {
					t.Fatal(err)
				}
			case "workspace-parent":
				_, err := NewWorkspaceServer(f.pool, f.queries, limits.Defaults(), nil).DeleteWorkspace(
					ctx, &workspacev1.DeleteWorkspaceRequest{WorkspaceId: workspaceID.String()},
				)
				if err != nil {
					t.Fatal(err)
				}
			}
			session, sent := recordingSession(f)
			if err := session.reconcileInventory(ctx, &agentv1.Inventory{Entries: []*agentv1.InventoryEntry{{
				PlacementId: retired.ID.String(), Revision: retired.DesiredRevision - 1,
			}}}); err != nil {
				t.Fatal(err)
			}
			if len(*sent) != 1 {
				t.Fatalf("messages = %v, want pruning without resending failed Delete", *sent)
			}
			prune := (*sent)[0].GetKeepWorkspaces()
			if len(prune.GetEnvironments()) != 0 ||
				!slices.Equal(prune.GetOrphanPlacementIds(), []string{retired.ID.String()}) {
				t.Fatalf("prune = %v, want failed deletion pruned without retaining its namespace", prune)
			}
		})
	}
}

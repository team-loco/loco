package service

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/configplan"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
)

// addPreview creates a preview of base in the fixture's workspace that expires at expiresAt.
func (f *deployFixture) addPreview(t *testing.T, base uuid.UUID, slug string, expiresAt time.Time) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := f.pool.QueryRow(context.Background(), `
WITH e AS (
    INSERT INTO environments (workspace_id, slug, name, created_by, kind)
    SELECT workspace_id, $2, $2, created_by, 'preview' FROM environments WHERE id = $1
    RETURNING id, workspace_id
)
INSERT INTO preview_environments (environment_id, workspace_id, base_environment_id, repository, git_ref, expires_at)
SELECT id, workspace_id, $1, 'acme/app', 'feature', $3 FROM e
RETURNING environment_id`, base, slug, expiresAt).Scan(&id)
	if err != nil {
		t.Fatalf("add preview %s: %v", slug, err)
	}
	return id
}

func (f *deployFixture) environmentExists(t *testing.T, id uuid.UUID) bool {
	t.Helper()
	var exists bool
	if err := f.pool.QueryRow(context.Background(),
		"SELECT EXISTS (SELECT 1 FROM environments WHERE id = $1)", id).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

// livePlacements counts the placements of the environment that are not marked deleted.
func (f *deployFixture) livePlacements(t *testing.T, environmentID uuid.UUID) int {
	t.Helper()
	var count int
	if err := f.pool.QueryRow(context.Background(),
		"SELECT count(*) FROM placements WHERE environment_id = $1 AND NOT desired_deleted",
		environmentID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (f *deployFixture) environmentDeploymentCount(t *testing.T, environmentID uuid.UUID) int {
	t.Helper()
	var count int
	if err := f.pool.QueryRow(context.Background(),
		"SELECT count(*) FROM deployment_requests WHERE environment_id = $1", environmentID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestDeletingAPreviewTearsDownItsDeploymentsAndLeavesItsBase(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.markClustersHealthy(t)
	preview := f.addPreview(t, f.envID, "pr-7", time.Now().Add(time.Hour))
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatal(err)
	}
	if _, err := deployServiceIn(t, f, imageService(), preview); err != nil {
		t.Fatal(err)
	}
	if f.livePlacements(t, preview) == 0 {
		t.Fatal("the preview deployment placed nothing")
	}

	server := NewEnvironmentServer(f.pool, f.queries, testKeys("k1"), limits.Defaults(), nil, nil)
	if _, err := server.DeleteEnvironment(f.tenant.owner(t), &environmentv1.DeleteEnvironmentRequest{
		EnvironmentId: preview.String(),
	}); err != nil {
		t.Fatalf("delete preview with deployments: %v", err)
	}
	if f.environmentExists(t, preview) {
		t.Error("the preview environment remains")
	}
	if n := f.environmentDeploymentCount(t, preview); n != 0 {
		t.Errorf("%d preview deployments remain", n)
	}
	if n := f.livePlacements(t, preview); n != 0 {
		t.Errorf("%d preview placements are not marked deleted", n)
	}
	var deleted int
	if err := f.pool.QueryRow(t.Context(), "SELECT count(*) FROM placements WHERE environment_id = $1 AND desired_deleted",
		preview).
		Scan(&deleted); err != nil ||
		deleted == 0 {
		t.Errorf("no preview placement left for the agent to delete (%d, %v)", deleted, err)
	}
	f.acknowledgeTombstones(t, preview)
	if f.livePlacements(t, f.envID) == 0 || f.environmentDeploymentCount(t, f.envID) == 0 {
		t.Error("deleting the preview removed its base environment's deployment")
	}
	// A standard environment with a deployment still refuses deletion.
	_, err := server.DeleteEnvironment(f.tenant.owner(t), &environmentv1.DeleteEnvironmentRequest{
		EnvironmentId: f.envID.String(),
	})
	wantCode(t, err, ErrEnvironmentInUse.Code())
}

// acknowledgeTombstones has each cluster acknowledge the deletion of the environment's placements
// it is sent, and fails unless that removes them.
func (f *deployFixture) acknowledgeTombstones(t *testing.T, environmentID uuid.UUID) {
	t.Helper()
	rows, err := f.pool.Query(t.Context(), `SELECT id, cluster_id, desired_revision FROM placements
WHERE environment_id = $1 AND desired_deleted`, environmentID)
	if err != nil {
		t.Fatal(err)
	}
	tombstones, err := pgx.CollectRows(rows, pgx.RowToStructByPos[genDb.DeleteAppliedPlacementParams])
	if err != nil {
		t.Fatal(err)
	}
	for _, tombstone := range tombstones {
		sent, listErr := f.queries.ListClusterPlacementRevisions(t.Context(), tombstone.ClusterID)
		if listErr != nil {
			t.Fatal(listErr)
		}
		if !slices.ContainsFunc(sent, func(r genDb.ListClusterPlacementRevisionsRow) bool {
			return r.ID == tombstone.ID && r.DesiredDeleted
		}) {
			t.Errorf("cluster %s is not sent the deletion of placement %s", tombstone.ClusterID, tombstone.ID)
		}
		removed, ackErr := f.queries.DeleteAppliedPlacement(t.Context(), tombstone)
		if ackErr != nil || removed != 1 {
			t.Errorf("acknowledging placement %s's deletion removed %d (%v)", tombstone.ID, removed, ackErr)
		}
	}
}

func TestPreviewSweeperPassesPreviewsItCannotTearDown(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	// A preview row over a standard environment fails every teardown. More of them than one batch
	// expired before the preview that can go.
	if _, err := f.pool.Exec(t.Context(), `
WITH e AS (
    INSERT INTO environments (workspace_id, slug, name, created_by)
    SELECT workspace_id, 'broken-' || n, 'broken-' || n, created_by
    FROM environments, generate_series(1, $2::int) n WHERE id = $1
    RETURNING id, workspace_id
)
INSERT INTO preview_environments (environment_id, workspace_id, base_environment_id, repository, git_ref, expires_at)
SELECT id, workspace_id, $1, 'acme/app', 'feature', NOW() - interval '1 day' FROM e`,
		f.envID, previewSweepBatch+1); err != nil {
		t.Fatal(err)
	}
	expired := f.addPreview(t, f.envID, "pr-1", time.Now().Add(-time.Minute))

	if err := NewPreviewSweeper(f.pool, nil).Run(t.Context()); err == nil {
		t.Error("the sweep reported no error for the previews it could not tear down")
	}
	if f.environmentExists(t, expired) {
		t.Error("previews that fail their teardown kept a later expired preview")
	}
}

func TestPreviewSweeperTearsDownOnlyExpiredPreviews(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.markClustersHealthy(t)
	expired := f.addPreview(t, f.envID, "pr-1", time.Now().Add(-time.Minute))
	live := f.addPreview(t, f.envID, "pr-2", time.Now().Add(time.Hour))
	if _, err := deployServiceIn(t, f, imageService(), expired); err != nil {
		t.Fatal(err)
	}

	if err := NewPreviewSweeper(f.pool, nil).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.environmentExists(t, expired) {
		t.Error("the expired preview remains")
	}
	f.acknowledgeTombstones(t, expired)
	if n := f.livePlacements(t, expired); n != 0 {
		t.Errorf("%d placements of the expired preview are not marked deleted", n)
	}
	if !f.environmentExists(t, live) {
		t.Error("the sweeper deleted a preview that has not expired")
	}
	var actor genDb.PrincipalType
	if err := f.pool.QueryRow(t.Context(), `SELECT principal_type FROM audit_log
WHERE action = 'environment.deleted' AND environment_id = $1`, expired).Scan(&actor); err != nil {
		t.Fatalf("read the expiry's audit record: %v", err)
	}
	if actor != genDb.PrincipalTypeSystem {
		t.Errorf("the expiry is recorded as %s, want system", actor)
	}
}

func TestPreviewsAreListedOnRequestAndTakeNoEnvironmentSlot(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	workspaceID := f.workspaceID(t)
	server := NewEnvironmentServer(f.pool, f.queries, testKeys("k1"), limits.Defaults(), nil, nil)
	ctx := f.tenant.owner(t)
	// The default environment takes one slot; this fills the rest.
	for range limits.EnvironmentsPerWorkspace.Value(limits.Defaults()) - 2 {
		if _, err := server.CreateEnvironment(ctx, newEnvironmentRequest(workspaceID.String())); err != nil {
			t.Fatal(err)
		}
	}
	preview := f.addPreview(t, f.envID, "pr-3", time.Now().Add(time.Hour))
	if _, err := server.CreateEnvironment(ctx, newEnvironmentRequest(workspaceID.String())); err != nil {
		t.Fatalf("a preview took the workspace's last environment slot: %v", err)
	}

	kinds := func(includePreviews bool) map[string]environmentv1.EnvironmentKind {
		t.Helper()
		listed, err := server.ListEnvironments(ctx, &environmentv1.ListEnvironmentsRequest{
			WorkspaceId: workspaceID.String(), IncludePreviews: includePreviews,
		})
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]environmentv1.EnvironmentKind{}
		for _, env := range listed.GetEnvironments() {
			found[env.GetId()] = env.GetKind()
		}
		return found
	}
	if _, listed := kinds(false)[preview.String()]; listed {
		t.Error("ListEnvironments lists a preview without include_previews")
	}
	all := kinds(true)
	if all[preview.String()] != environmentv1.EnvironmentKind_ENVIRONMENT_KIND_PREVIEW {
		t.Errorf("preview kind = %v", all[preview.String()])
	}
	if all[f.envID.String()] != environmentv1.EnvironmentKind_ENVIRONMENT_KIND_STANDARD {
		t.Errorf("standard kind = %v", all[f.envID.String()])
	}
	defaultEnvironment, err := f.queries.GetWorkspaceDefaultEnvironment(t.Context(), workspaceID)
	if err != nil || defaultEnvironment.Kind != genDb.EnvironmentKindStandard {
		t.Errorf("default environment = %v (%v), want a standard one", defaultEnvironment, err)
	}
	contents, err := f.queries.CountWorkspaceContents(t.Context(), []uuid.UUID{workspaceID})
	if err != nil {
		t.Fatal(err)
	}
	standard := len(kinds(false))
	if len(contents) != 1 || int(contents[0].EnvironmentCount) != standard {
		t.Errorf("workspace contents = %+v, want %d environments", contents, standard)
	}
}

func TestPlanRefusesAPreviewAsAnEnvironmentOverride(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.markClustersHealthy(t)
	f.addPreview(t, f.envID, "pr-4", time.Now().Add(time.Hour))
	file := planFileHeader + planFileNew + "    environments:\n      pr-4:\n        env: { LOG_LEVEL: debug }\n"

	resp, err := plan(t, f, file, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	refused := false
	for _, planErr := range resp.GetErrors() {
		refused = refused || strings.Contains(planErr.GetMessage(), configplan.ErrUnknownEnvironment.Error())
	}
	if !refused {
		t.Fatalf("plan errors = %v, want the preview pr-4 refused as an environment", resp.GetErrors())
	}
}

const previewWorkerFile = planFileHeader + `  worker:
    image: nginx:1.27
    port: 8080
    domains: [worker.loco.test]
    env: { LOG_LEVEL: warn }
    regions:
      us-ca-1: { cpu: 100m, memory: 64Mi, replicas: { min: 1, max: 1 } }
    environments:
      preview:
        env: { LOG_LEVEL: trace }
`

func TestApplyingToAPreviewResolvesThePreviewOverrideAndItsHostnames(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	preview := f.addPreview(t, f.envID, "pr-7", time.Now().Add(time.Hour))

	applyOK(t, f, previewWorkerFile, applyOptions{})
	applyOK(t, f, previewWorkerFile, applyOptions{environmentID: preview})

	base := f.workerPayload(t, f.clusterID).AppSpec.ServiceSpec
	if base.Routing.HostName != applyWorkerDomain || base.Deployment.Env["LOG_LEVEL"] != "warn" {
		t.Fatalf("base spec = %+v, want worker.loco.test and LOG_LEVEL warn", base)
	}
	copied := f.workerPayloadIn(t, f.clusterID, preview).AppSpec.ServiceSpec
	if copied.Routing.HostName != "worker-pr-7.loco.test" || copied.Deployment.Env["LOG_LEVEL"] != "trace" {
		t.Fatalf("preview spec = %+v, want worker-pr-7.loco.test and LOG_LEVEL trace", copied)
	}
	wantCleanPlanIn(t, f, preview, previewWorkerFile)
}

func (f *deployFixture) addQueuedBuild(t *testing.T, environmentID uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := f.pool.QueryRow(t.Context(), `
INSERT INTO builds (platform, resource_id, cluster_id, status, source_type, source_key, source_size,
                    image_repository, requested_by_audit_id, origin_environment_id)
VALUES ('linux/amd64', $1, $2, 'queued', 'upload', 'src/' || gen_random_uuid(), 1, 'registry.loco.test/app', $3, $4)
RETURNING id`, f.resourceID, f.clusterID, f.requestedBy, environmentID).Scan(&id)
	if err != nil {
		t.Fatalf("add queued build: %v", err)
	}
	return id
}

func (f *deployFixture) buildStatus(t *testing.T, id uuid.UUID) genDb.BuildStatus {
	t.Helper()
	var status genDb.BuildStatus
	if err := f.pool.QueryRow(t.Context(), "SELECT status FROM builds WHERE id = $1", id).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}

func TestDeletingABaseEnvironmentTearsDownItsPreviewsAndTheirBuilds(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	staging := f.addStagingEnvironment(t)
	preview := f.addPreview(t, staging, "pr-9", time.Now().Add(time.Hour))
	previewBuild := f.addQueuedBuild(t, preview)
	baseBuild := f.addQueuedBuild(t, f.envID)

	server := NewEnvironmentServer(f.pool, f.queries, testKeys("k1"), limits.Defaults(), nil, nil)
	if _, err := server.DeleteEnvironment(f.tenant.owner(t), &environmentv1.DeleteEnvironmentRequest{
		EnvironmentId: staging.String(),
	}); err != nil {
		t.Fatalf("delete the base of a preview: %v", err)
	}
	if f.environmentExists(t, staging) || f.environmentExists(t, preview) {
		t.Fatal("the base or its preview remains")
	}
	if status := f.buildStatus(t, previewBuild); status != genDb.BuildStatusCanceled {
		t.Errorf("the preview's build is %s, want canceled", status)
	}
	if status := f.buildStatus(t, baseBuild); status != genDb.BuildStatusQueued {
		t.Errorf("another environment's build is %s, want queued", status)
	}
}

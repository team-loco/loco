package service

import (
	"testing"

	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
)

func (f *deployFixture) seedDeployment(
	t *testing.T,
	clusterID uuid.UUID,
	region, status string,
	age string,
) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	placement := status
	if status == string(genDb.DeploymentStatusBuilding) {
		placement = string(genDb.PlacementStatusPending)
	}
	if err := f.pool.QueryRow(t.Context(), `INSERT INTO deployment_requests
		(resource_id,environment_id,spec,spec_version,trigger,requested_by_audit_id,started_at,created_at)
		VALUES ($1,$2,jsonb_build_object('regions',jsonb_build_object($3::text,jsonb_build_object('minReplicas',
    1))),1,'deploy',$4,
		CASE WHEN $5::text IN ('running','superseded') THEN NOW()-$6::interval ELSE NULL END,NOW()-$6::interval)
		RETURNING id`, f.resourceID, f.envID, region, f.requestedBy, status, age).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `INSERT INTO deployment_region_results
		(deployment_id,cluster_id,region,outcome,deployed,started_at,completed_at,revision,snapshot)
		VALUES ($1,$2,$3,$4::text::placement_status,false,CASE WHEN $4::text IN ('running','superseded') THEN
    NOW()-$5::interval ELSE NULL END,
		CASE WHEN $4::text IN ('failed','canceled','superseded') THEN NOW()-$5::interval ELSE NULL END,1,'{}')
`, id, clusterID, region, placement, age); err != nil {
		t.Fatal(err)
	}

	return id
}

func (f *deployFixture) deploymentExists(t *testing.T, id uuid.UUID) bool {
	t.Helper()
	var exists bool
	if err := f.pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM deployments WHERE id = $1)`, id).
		Scan(&exists); err != nil {
		t.Fatalf("look up deployment: %v", err)
	}
	return exists
}

func TestDeploymentHistoryKeepsActiveUnfinishedAndPlacedDeployments(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.setLimit(t, limits.DeploymentHistory, 2)
	finished := f.seedDeployment(t, f.clusterID, testRegion, "superseded", "5 days")
	unfinished := f.seedDeployment(t, f.otherCluster, statusSecondRegion, "building", "4 days")
	placed := f.seedDeployment(t, f.otherCluster, testRegion, "failed", "3 days")
	running := f.seedDeployment(t, f.otherCluster, "us-va-1", "running", "2 days")
	if _, err := f.pool.Exec(t.Context(), `
INSERT INTO placements (resource_id, cluster_id, region, deployment_id, environment_id, desired_spec)
VALUES ($1, $2, $3, $4, $5, '{}')
`, f.resourceID, f.otherCluster, testRegion, placed, f.envID); err != nil {
		t.Fatalf("seed placement: %v", err)
	}

	for range 2 {
		if _, err := f.deploy(t.Context(), staticSpec); err != nil {
			t.Fatalf("deploy: %v", err)
		}
	}

	if f.deploymentExists(t, finished) {
		t.Error("the finished deployment past the history limit survived")
	}
	for name, id := range map[string]uuid.UUID{"unfinished": unfinished, "placed": placed, "live": running} {
		if !f.deploymentExists(t, id) {
			t.Errorf("the %s deployment past the history limit was deleted", name)
		}
	}
}

func TestDeployWithoutLoadedLimitsDeletesNoHistory(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	finished := f.seedDeployment(t, f.clusterID, testRegion, "superseded", "5 days")

	err := withTx(t.Context(), f.pool, func(qtx *genDb.Queries) error {
		_, err := recordTestDeployment(
			t.Context(),
			qtx,
			limits.Effective{},
			f.paramsFor(f.clusterID),
			staticSpec,
		)
		return err
	})

	if err == nil {
		t.Error("the deployment went ahead without the organization's limits")
	}
	if !f.deploymentExists(t, finished) {
		t.Error("the deployment without the organization's limits deleted its history")
	}
}

func TestRegionUpdateKeepsThePreviousDeployment(t *testing.T) {
	t.Parallel()
	f := prepareRegionUpdate(t)
	previous := f.activeDeployments(t, f.envID)[0].ID
	targets, revision := regionTargets(t, f)
	targets[testRegion].Cpu = biggerCPU
	if err := updateResourceRegions(t, f, targets, revision); err != nil {
		t.Fatal(err)
	}

	if !f.deploymentExists(t, previous) {
		t.Error("the region update deleted the deployment it replaced")
	}
}

func (f *buildFixture) seedBuild(t *testing.T, status string, sourceDeleted, imageDeleted bool, age string) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	if _, err := f.pool.Exec(t.Context(), `
INSERT INTO builds (platform, id, resource_id, status, source_type, source_key, source_size, dockerfile_path,
                    image_repository, image_digest, requested_by_audit_id, created_at, finished_at,
                    source_deleted_at, image_deletion_started_at, image_deleted_at)
VALUES ('linux/amd64', $1, $2, $3::build_status, 'upload', $7, 1, 'Dockerfile', 'registry.test/app',
        CASE WHEN $3 = 'succeeded' THEN 'sha256:' || md5($7) END, $8,
        NOW() - $6::interval,
        CASE WHEN $3 IN ('succeeded', 'failed', 'canceled') THEN NOW() - $6::interval END,
        CASE WHEN $4 THEN NOW() END, CASE WHEN $5 THEN NOW() END, CASE WHEN $5 THEN NOW() END)`,
		id, f.resourceID, status, sourceDeleted, imageDeleted, age, id.String(), f.requestedBy); err != nil {
		t.Fatalf("seed build: %v", err)
	}
	return id
}

func (f *buildFixture) buildExists(t *testing.T, id uuid.UUID) bool {
	t.Helper()
	var exists bool
	if err := f.pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM builds WHERE id = $1)`, id).
		Scan(&exists); err != nil {
		t.Fatalf("look up build: %v", err)
	}
	return exists
}

func TestBuildHistoryKeepsBuildsTheSweepersStillNeed(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	f.setLimit(t, limits.BuildHistory, 1)
	swept := f.seedBuild(t, "succeeded", true, true, "6 days")
	sweptFailure := f.seedBuild(t, "failed", true, false, "5 days")
	imageKept := f.seedBuild(t, "succeeded", true, false, "4 days")
	sourceKept := f.seedBuild(t, "failed", false, false, "3 days")
	running := f.seedBuild(t, "running", false, false, "2 days")

	f.create(t, 1)

	for name, id := range map[string]uuid.UUID{"swept": swept, "swept failure": sweptFailure} {
		if f.buildExists(t, id) {
			t.Errorf("the %s build past the history limit survived", name)
		}
	}
	for name, id := range map[string]uuid.UUID{
		"undeleted image":  imageKept,
		"undeleted source": sourceKept,
		"running":          running,
	} {
		if !f.buildExists(t, id) {
			t.Errorf("the build with an %s past the history limit was deleted", name)
		}
	}
}

func (f *deployFixture) pruneHistory(t *testing.T, keep int32) {
	t.Helper()
	if _, err := f.queries.PruneDeploymentHistory(t.Context(), genDb.PruneDeploymentHistoryParams{
		ResourceID: f.resourceID, EnvironmentID: f.envID, Keep: keep,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPruningRemovesAReplacedCrashedRollout(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	id := f.deployAs(t, genDb.DeploymentActorTypeUser, f.userID)
	f.reportStatus(t, stoppedReport())
	f.deployAs(t, genDb.DeploymentActorTypeUser, f.userID)
	f.reportStatus(t, &agentv1.PlacementStatus{Available: true, Healthy: true, Deployed: true})
	f.pruneHistory(t, 1)
	if f.deploymentExists(t, id) {
		t.Fatal("pruning kept the replaced crashed rollout")
	}
}

func TestPruningKeepsACrashedRolloutARegionStillRuns(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.deployAs(t, genDb.DeploymentActorTypeUser, f.userID)
	f.reportStatus(t, &agentv1.PlacementStatus{Available: true, Healthy: true, Deployed: true})
	id := f.deployAs(t, genDb.DeploymentActorTypeUser, f.userID)
	f.reportStatus(t, stoppedReport())
	if got := f.deploymentStatus(t, id); got != genDb.DeploymentStatusCrashed {
		t.Fatalf("current rollout = %s, want crashed", got)
	}
	f.pruneHistory(t, 0)
	if !f.deploymentExists(t, id) {
		t.Fatal("pruning removed the crashed rollout the region still runs")
	}
}

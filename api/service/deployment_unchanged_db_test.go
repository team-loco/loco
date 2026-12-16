package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

const (
	otherImageDigest = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	largerRegionSpec = `{"routing":{"port":8080},"regions":{"us-ca-1":{"enabled":true,"cpu":"200m",` +
		`"memory":"64Mi","minReplicas":1,"maxReplicas":1}}}`
)

// deployRunning deploys a build of testImageDigest serving port 8080 and reports its placement running and deployed.
func (f *buildFixture) deployRunning(t *testing.T) uuid.UUID {
	t.Helper()
	buildID := f.queued(t)
	id := deployBuildWith(t, f, buildID, sameRegionSpec)
	f.succeedWith(t, buildID, testImageDigest)
	f.reportDeployed(t)
	if got := f.deploymentStatus(t, id); got != genDb.DeploymentStatusRunning {
		t.Fatalf("first deployment status = %s", got)
	}
	return id
}

// reportDeployed reports the placement's current revision available, healthy and deployed.
func (f *buildFixture) reportDeployed(t *testing.T) {
	t.Helper()
	p := f.placement(t, f.clusterID)
	f.agentServer().recordStatus(f.ctx, f.clusterID, 0, &agentv1.PlacementStatus{
		PlacementId: p.ID.String(), ObservedRevision: p.DesiredRevision, Available: true, Healthy: true, Deployed: true,
	})
}

func (f *buildFixture) succeedWith(t *testing.T, buildID, digest string) {
	t.Helper()
	status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	status.ImageDigest = digest
	if err := f.agentServer().recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), status); err != nil {
		t.Fatal(err)
	}
}

func deployBuildWith(t *testing.T, f *buildFixture, buildID, resourceSpec string) uuid.UUID {
	t.Helper()
	seedDeployment(t, f.deployFixture, resourceSpec)
	response, err := deployService(t, f.deployFixture, &deploymentv1.ServiceDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &buildID},
		Port:  new(int32(8080)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return uuid.MustParse(response.GetDeploymentId())
}

// requireKeptRunning checks the region still runs the running deployment at the same revision and
// the next deployment ended superseded by it with an Unchanged activity entry.
func requireKeptRunning(t *testing.T, f *buildFixture, running, next uuid.UUID, revision int64) {
	t.Helper()
	p := f.placement(t, f.clusterID)
	if p.DeploymentID == nil || *p.DeploymentID != running || p.DesiredRevision != revision ||
		p.PendingDeploymentID != nil {
		t.Fatalf("placement deployment=%v revision=%d pending=%v, want %s at %d",
			p.DeploymentID, p.DesiredRevision, p.PendingDeploymentID, running, revision)
	}
	if got := f.deploymentStatus(t, running); got != genDb.DeploymentStatusRunning {
		t.Fatalf("running deployment status = %s", got)
	}
	if got := f.deploymentStatus(t, next); got != genDb.DeploymentStatusSuperseded {
		t.Fatalf("unchanged deployment status = %s", got)
	}
	regions, err := f.queries.ListDeploymentPlacements(f.ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	if len(regions) != 1 || regions[0].SupersededBy == nil || *regions[0].SupersededBy != running ||
		regions[0].StartedAt != nil {
		t.Fatalf("unchanged regions = %+v", regions)
	}
	var unchanged int
	const activity = `SELECT count(*) FROM deployment_activity WHERE deployment_id = $1 AND message = 'Unchanged'`
	if err := f.pool.QueryRow(f.ctx, activity, next).Scan(&unchanged); err != nil {
		t.Fatal(err)
	}
	if unchanged != 1 {
		t.Fatalf("Unchanged activity entries = %d", unchanged)
	}
	if ready := f.readyEvents(t, next); ready != 1 {
		t.Fatalf("deployment.ready events = %d, want 1", ready)
	}
	if stored, err := f.queries.GetDeploymentByID(f.ctx, next); err != nil || stored.CompletedAt == nil {
		t.Fatalf("unchanged deployment completed_at = %v (%v)", stored.CompletedAt, err)
	}
}

func TestADeployOfTheRunningImageRollsOutNothing(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	running := f.deployRunning(t)
	revision := f.placement(t, f.clusterID).DesiredRevision

	buildID := f.queued(t)
	next := deployBuildWith(t, f, buildID, sameRegionSpec)
	f.succeedWith(t, buildID, testImageDigest)

	requireKeptRunning(t, f, running, next, revision)
	stored, err := f.queries.GetDeploymentByID(f.ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	if stored.ImageDigest != testImageDigest {
		t.Fatalf("unchanged deployment image digest = %q", stored.ImageDigest)
	}
}

func TestADeployOfAnAlreadyBuiltRunningImageRollsOutNothing(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	running := f.deployRunning(t)
	revision := f.placement(t, f.clusterID).DesiredRevision

	buildID := f.queued(t)
	f.succeedWith(t, buildID, testImageDigest)
	next := deployBuildWith(t, f, buildID, sameRegionSpec)

	requireKeptRunning(t, f, running, next, revision)
}

// readSecret makes every deployment and placement of the fixture's service read secret TOKEN,
// placed an hour ago.
func readSecret(t *testing.T, f *buildFixture) {
	t.Helper()
	f.exec(t, `UPDATE deployment_requests SET secret_env = '{"TOKEN":"${{ secrets.TOKEN }}"}' WHERE resource_id = $1`)
	f.exec(
		t,
		`UPDATE placements SET secret_env = '{"TOKEN":"${{ secrets.TOKEN }}"}', placed_at = now() - interval '1 hour'
		WHERE resource_id = $1`,
	)
}

// setSecret stores secret TOKEN in the fixture's environment, last changed the given interval ago.
func setSecret(t *testing.T, f *buildFixture, ago string) {
	t.Helper()
	const insert = `INSERT INTO secrets (environment_id, name, nonce, ciphertext, created_by_audit_id,
	    updated_by_audit_id, updated_at)
	SELECT environment_id, 'TOKEN', '\x00', '\x00', requested_by_audit_id, requested_by_audit_id, now() - $2::interval
	FROM deployment_requests WHERE resource_id = $1 LIMIT 1`
	if _, err := f.pool.Exec(f.ctx, insert, f.resourceID, ago); err != nil {
		t.Fatal(err)
	}
}

func (f *buildFixture) exec(t *testing.T, statement string) {
	t.Helper()
	if _, err := f.pool.Exec(f.ctx, statement, f.resourceID); err != nil {
		t.Fatal(err)
	}
}

// addDomain gives the fixture's service a public hostname in its environment.
func addDomain(t *testing.T, f *buildFixture) {
	t.Helper()
	f.exec(t, `INSERT INTO resource_domains (resource_id, environment_id, domain, domain_source, subdomain_label,
		app_domain) SELECT resource_id, environment_id, 'svc.onloco.test', 'app', 'svc', 'onloco.test'
		FROM resource_environments WHERE resource_id = $1`)
}

func TestADeployKeepsTheRegionWhenNothingItRunsChanged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		before func(t *testing.T, f *buildFixture)
	}{
		{
			name: "a push",
			before: func(t *testing.T, f *buildFixture) {
				t.Helper()
				f.exec(t, `UPDATE deployment_requests SET trigger = 'push'
					WHERE id = (SELECT id FROM deployment_requests WHERE resource_id = $1 ORDER BY created_at DESC LIMIT 1)`)
			},
		},
		{
			name: "a secret it reads that did not change",
			before: func(t *testing.T, f *buildFixture) {
				t.Helper()
				readSecret(t, f)
				setSecret(t, f, "2 hours")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newBuildFixture(t)
			running := f.deployRunning(t)
			revision := f.placement(t, f.clusterID).DesiredRevision
			buildID := f.queued(t)
			next := deployBuildWith(t, f, buildID, sameRegionSpec)
			tc.before(t, f)
			f.succeedWith(t, buildID, testImageDigest)

			requireKeptRunning(t, f, running, next, revision)
		})
	}
}

func TestADeployKeepsARestartedRegionThatReadsASecretChangedBeforeTheRestart(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	running := f.deployRunning(t)
	buildID := f.queued(t)
	next := deployBuildWith(t, f, buildID, sameRegionSpec)
	readSecret(t, f)
	setSecret(t, f, "30 minutes")
	if _, err := f.queries.RestartResourcePlacements(f.ctx, genDb.RestartResourcePlacementsParams{
		ResourceID: f.resourceID, EnvironmentID: f.envID, RestartTime: placementRestartTime(time.Now()),
	}); err != nil {
		t.Fatal(err)
	}
	f.reportDeployed(t)
	revision := f.placement(t, f.clusterID).DesiredRevision
	f.succeedWith(t, buildID, testImageDigest)

	requireKeptRunning(t, f, running, next, revision)
}

func TestADeployRollsOutWhenTheRegionWouldChange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		digest string
		spec   string
		before func(t *testing.T, f *buildFixture)
	}{
		{name: "another image", digest: otherImageDigest, spec: sameRegionSpec},
		{name: "another configuration", digest: testImageDigest, spec: largerRegionSpec},
		{name: "a new domain", digest: testImageDigest, spec: sameRegionSpec, before: addDomain},
		{
			name: "a failed rollout", digest: testImageDigest, spec: sameRegionSpec,
			before: func(t *testing.T, f *buildFixture) {
				t.Helper()
				f.exec(t, `UPDATE placements SET status = 'failed' WHERE resource_id = $1`)
			},
		},
		{
			name: "a rollout not yet deployed", digest: testImageDigest, spec: sameRegionSpec,
			before: func(t *testing.T, f *buildFixture) {
				t.Helper()
				f.exec(t, `UPDATE placements SET deployed = false WHERE resource_id = $1`)
			},
		},
		{
			name: "a secret changed since the placement", digest: testImageDigest, spec: sameRegionSpec,
			before: func(t *testing.T, f *buildFixture) {
				t.Helper()
				readSecret(t, f)
				setSecret(t, f, "30 minutes")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newBuildFixture(t)
			f.deployRunning(t)
			buildID := f.queued(t)
			next := deployBuildWith(t, f, buildID, tc.spec)
			if tc.before != nil {
				tc.before(t, f)
			}
			f.succeedWith(t, buildID, tc.digest)

			if p := f.placement(t, f.clusterID); p.DeploymentID == nil || *p.DeploymentID != next {
				t.Fatalf("placement deployment = %v, want %s", p.DeploymentID, next)
			}
			if got := f.deploymentStatus(t, next); got != genDb.DeploymentStatusDeploying {
				t.Fatalf("next deployment status = %s", got)
			}
		})
	}
}

func TestADeployOfAnAlreadyBuiltImageRollsOutANewDomain(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	f.deployRunning(t)
	buildID := f.queued(t)
	f.succeedWith(t, buildID, testImageDigest)
	addDomain(t, f)
	next := deployBuildWith(t, f, buildID, sameRegionSpec)

	if p := f.placement(t, f.clusterID); p.DeploymentID == nil || *p.DeploymentID != next {
		t.Fatalf("placement deployment = %v, want %s", p.DeploymentID, next)
	}
}

func TestADeployRollsOutOnlyTheRegionsItChanges(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	dbtest.SeedRegion(t, f.pool, otherRegion)
	if _, err := f.pool.Exec(f.ctx, `UPDATE clusters SET region = $2, is_default = false WHERE id = $1`,
		f.otherCluster, otherRegion); err != nil {
		t.Fatal(err)
	}
	const twoRegions = `{"routing":{"port":8080},"regions":{` +
		`"us-ca-1":{"enabled":true,"cpu":"100m","memory":"64Mi","minReplicas":1,"maxReplicas":1},` +
		`"us-va-1":{"enabled":true,"cpu":"100m","memory":"64Mi","minReplicas":1,"maxReplicas":1}}}`
	deploy := func(buildID string) uuid.UUID {
		t.Helper()
		seedDeployment(t, f.deployFixture, twoRegions)
		response, err := deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
			ResourceId:    f.resourceID.String(),
			Regions:       []string{testRegion, otherRegion},
			EnvironmentId: f.envID.String(),
			Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{
				Service: &deploymentv1.ServiceDeploymentSpec{
					Build: &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &buildID},
				},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return uuid.MustParse(response.GetDeploymentId())
	}
	first := f.queued(t)
	running := deploy(first)
	f.succeedWith(t, first, testImageDigest)
	for _, cluster := range []uuid.UUID{f.clusterID, f.otherCluster} {
		p := f.placement(t, cluster)
		f.agentServer().recordStatus(f.ctx, cluster, 0, &agentv1.PlacementStatus{
			PlacementId:      p.ID.String(),
			ObservedRevision: p.DesiredRevision,
			Available:        true,
			Healthy:          true,
			Deployed:         true,
		})
	}
	if _, err := f.pool.Exec(f.ctx, `UPDATE placements SET status = 'failed' WHERE cluster_id = $1`,
		f.otherCluster); err != nil {
		t.Fatal(err)
	}
	keptRevision := f.placement(t, f.clusterID).DesiredRevision

	second := f.queued(t)
	next := deploy(second)
	f.succeedWith(t, second, testImageDigest)

	kept := f.placement(t, f.clusterID)
	if kept.DeploymentID == nil || *kept.DeploymentID != running || kept.DesiredRevision != keptRevision {
		t.Fatalf("unchanged region placement = %v at %d, want %s at %d",
			kept.DeploymentID, kept.DesiredRevision, running, keptRevision)
	}
	if moved := f.placement(t, f.otherCluster); moved.DeploymentID == nil || *moved.DeploymentID != next {
		t.Fatalf("failed region placement = %v, want %s", moved.DeploymentID, next)
	}
	if got := f.deploymentStatus(t, next); got != genDb.DeploymentStatusDeploying {
		t.Fatalf("next deployment status = %s", got)
	}
	if ready := f.readyEvents(t, next); ready != 0 {
		t.Fatalf("deployment.ready events before the rolled-out region is ready = %d", ready)
	}
	moved := f.placement(t, f.otherCluster)
	f.agentServer().recordStatus(f.ctx, f.otherCluster, 0, &agentv1.PlacementStatus{
		PlacementId:      moved.ID.String(),
		ObservedRevision: moved.DesiredRevision,
		Available:        true,
		Healthy:          true,
		Deployed:         true,
	})
	if got := f.deploymentStatus(t, next); got != genDb.DeploymentStatusRunning {
		t.Fatalf("next deployment status once its rolled-out region is ready = %s", got)
	}
	if ready := f.readyEvents(t, next); ready != 1 {
		t.Fatalf("deployment.ready events = %d, want 1", ready)
	}
}

// readyEvents counts the deployment.ready events recorded for the deployment.
func (f *buildFixture) readyEvents(t *testing.T, deployment uuid.UUID) int {
	t.Helper()
	var count int
	const query = `SELECT count(*) FROM events WHERE type = 'deployment.ready' AND subject_id = $1`
	if err := f.pool.QueryRow(f.ctx, query, deployment).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestARedeployOfTheRunningImageRollsOut(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	running := f.deployRunning(t)
	response, err := deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
		ResourceId:         f.resourceID.String(),
		Regions:            []string{testRegion},
		EnvironmentId:      f.envID.String(),
		Trigger:            deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_REDEPLOY,
		SourceDeploymentId: running.String(),
	})
	if err != nil {
		t.Fatal(err)
	}
	next := uuid.MustParse(response.GetDeploymentId())
	if p := f.placement(t, f.clusterID); p.DeploymentID == nil || *p.DeploymentID != next {
		t.Fatalf("placement deployment = %v, want the redeploy %s", p.DeploymentID, next)
	}
}

func TestUnchangedDeploymentsLeaveStartedDeploymentsInTheHistory(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	f.setLimit(t, limits.DeploymentHistory, 3)
	older := f.seedDeployment(t, f.otherCluster, testRegion, "superseded", "5 days")
	f.deployRunning(t)
	const deploys = 5
	unchanged := make([]uuid.UUID, 0, deploys)
	for range deploys {
		buildID := f.queued(t)
		unchanged = append(unchanged, deployBuildWith(t, f, buildID, sameRegionSpec))
		f.succeedWith(t, buildID, testImageDigest)
	}

	if !f.deploymentExists(t, older) {
		t.Error("unchanged deployments pushed a started deployment out of the history")
	}
	if f.deploymentExists(t, unchanged[0]) {
		t.Error("the oldest unchanged deployment past the history limit survived")
	}
	for _, id := range unchanged[1:] {
		if !f.deploymentExists(t, id) {
			t.Errorf("unchanged deployment %s within the history limit was deleted", id)
		}
	}
}

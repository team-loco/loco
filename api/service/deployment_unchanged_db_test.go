package service

import (
	"testing"

	"github.com/google/uuid"
	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

const (
	otherImageDigest = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	largerRegionSpec = `{"routing":{"port":8080},"regions":{"us-ca-1":{"enabled":true,"cpu":"200m",` +
		`"memory":"64Mi","minReplicas":1,"maxReplicas":1}}}`
)

// deployRunning deploys a build of testImageDigest and reports its placement running and deployed.
func (f *buildFixture) deployRunning(t *testing.T) uuid.UUID {
	t.Helper()
	buildID := f.queued(t)
	id := deployBuild(t, f, buildID)
	f.succeedWith(t, buildID, testImageDigest)
	p := f.placement(t, f.clusterID)
	f.agentServer().recordStatus(f.ctx, f.clusterID, 0, &agentv1.PlacementStatus{
		PlacementId: p.ID.String(), ObservedRevision: p.DesiredRevision, Available: true, Healthy: true, Deployed: true,
	})
	if got := f.deploymentStatus(t, id); got != genDb.DeploymentStatusRunning {
		t.Fatalf("first deployment status = %s", got)
	}
	return id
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
	next := deployBuild(t, f, buildID)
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
	next := deployBuild(t, f, buildID)

	requireKeptRunning(t, f, running, next, revision)
}

func TestADeployRollsOutWhenTheRegionWouldChange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		digest string
		spec   string
		before func(t *testing.T, f *buildFixture, running uuid.UUID)
	}{
		{name: "another image", digest: otherImageDigest, spec: sameRegionSpec},
		{name: "another configuration", digest: testImageDigest, spec: largerRegionSpec},
		{
			name: "a failed rollout", digest: testImageDigest, spec: sameRegionSpec,
			before: func(t *testing.T, f *buildFixture, _ uuid.UUID) {
				t.Helper()
				const failed = `UPDATE placements SET status = 'failed' WHERE resource_id = $1`
				if _, err := f.pool.Exec(f.ctx, failed, f.resourceID); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "a secret changed since the placement", digest: testImageDigest, spec: sameRegionSpec,
			before: func(t *testing.T, f *buildFixture, running uuid.UUID) {
				t.Helper()
				readSecret := `UPDATE deployment_requests SET secret_env = '{"TOKEN":"${{ secrets.TOKEN }}"}'
				WHERE resource_id = $1`
				if _, err := f.pool.Exec(f.ctx, readSecret, f.resourceID); err != nil {
					t.Fatal(err)
				}
				//nolint:gosec // a placeholder ciphertext, not a credential
				const setSecret = `INSERT INTO secrets (environment_id, name, nonce, ciphertext, created_by_audit_id,
				    updated_by_audit_id, updated_at)
				SELECT $1, 'TOKEN', '\x00', '\x00', requested_by_audit_id, requested_by_audit_id, clock_timestamp()
				FROM deployment_requests WHERE id = $2`
				if _, err := f.pool.Exec(f.ctx, setSecret, f.envID, running); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newBuildFixture(t)
			running := f.deployRunning(t)
			buildID := f.queued(t)
			next := deployBuildWith(t, f, buildID, tc.spec)
			if tc.before != nil {
				tc.before(t, f, running)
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

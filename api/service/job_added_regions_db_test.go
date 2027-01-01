package service

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const jobStoredValue = "stored"

// deployFailedBuild deploys the job from a build that then fails.
func deployFailedBuild(t *testing.T, job *jobFixture) {
	t.Helper()
	f := buildFixtureFor(t, job.deployFixture)
	buildID := f.queued(t)
	job.deployJob(t, &deploymentv1.JobDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &buildID},
	})
	status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_FAILED)
	if err := f.agentServer().recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), status); err != nil {
		t.Fatal(err)
	}
}

// storeJobRun stores args and a variable for the job.
func storeJobRun(t *testing.T, job *jobFixture) {
	t.Helper()
	run := &resourcev1.RunSettings{Args: []string{jobStoredValue}, Env: map[string]string{buildModeKey: jobStoredValue}}
	if err := saveRun(t, job.deployFixture, job.envID, run); err != nil {
		t.Fatalf("save the run settings: %v", err)
	}
}

func addJobRegion(t *testing.T, job *jobFixture) {
	t.Helper()
	job.updateSettings(t, func(spec *resourcev1.JobSpec) {
		spec.Regions[statusSecondRegion] = &resourcev1.RegionTarget{
			Enabled: true, Cpu: testRegionCPU, Memory: testRegionMemory,
		}
	})
}

func jobPlacements(t *testing.T, job *jobFixture) int {
	t.Helper()
	return job.count(t, `SELECT count(*) FROM deployment_regions dr JOIN deployments d ON d.id = dr.deployment_id
WHERE d.resource_id = $1 AND dr.desired_replicas > 0`)
}

func jobDeployments(t *testing.T, job *jobFixture) int {
	t.Helper()
	return job.count(t, `SELECT count(*) FROM deployments WHERE resource_id = $1`)
}

func TestJobSavesAfterAFailedFirstBuildOnlyStore(t *testing.T) {
	t.Parallel()
	job := newUndeployedJobFixture(t, testJobSchedule)
	deployFailedBuild(t, job)
	placed, deployed := jobPlacements(t, job), jobDeployments(t, job)

	job.updateSettings(t, func(spec *resourcev1.JobSpec) { spec.Schedule = testNightlySchedule })
	storeJobRun(t, job)

	if got := jobDeployments(t, job); got != deployed {
		t.Fatalf("deployments after the saves = %d, want %d", got, deployed)
	}
	if got := jobPlacements(t, job); got != placed {
		t.Fatalf("placements after the saves = %d, want %d", got, placed)
	}
	stored := storedRunOf(t, job.deployFixture, job.resourceID, job.envID)
	if stored.GetEnv()[buildModeKey] != jobStoredValue {
		t.Fatalf("stored run = %v, want the saved variable", stored)
	}
}

func TestJobRegionAddedWhereNothingRunsRunsTheStoredSettings(t *testing.T) {
	t.Parallel()
	job := newUndeployedJobFixture(t, testJobSchedule)
	job.addRegionCluster(t)
	deployFailedBuild(t, job)
	// An image saved while nothing runs replaces the failed build in the run settings alone.
	run := &resourcev1.RunSettings{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
		Args:  []string{jobStoredValue},
		Env:   map[string]string{buildModeKey: jobStoredValue},
	}
	if err := saveRun(t, job.deployFixture, job.envID, run); err != nil {
		t.Fatalf("save the run settings: %v", err)
	}
	image := storedRunOf(t, job.deployFixture, job.resourceID, job.envID).GetBuild().GetImage()

	addJobRegion(t, job)

	placed := job.jobSpecIn(t, secondClusterID(t, job.deployFixture)).Container
	if placed.Image != image || placed.Env[buildModeKey] != jobStoredValue ||
		!slices.Equal(placed.Args, []string{jobStoredValue}) {
		t.Fatalf("added region runs %+v, want the stored image, args and variables", placed)
	}
}

func TestJobRegionAddedBesideAFailedBuildCopiesWhatRuns(t *testing.T) {
	t.Parallel()
	job := newJobFixture(t, testJobSchedule)
	job.finishRollouts(t)
	job.addRegionCluster(t)
	running := job.jobSpec(t).Container.Image
	deployFailedBuild(t, job)

	addJobRegion(t, job)

	added := job.jobSpecIn(t, secondClusterID(t, job.deployFixture)).Container
	if added.Image != running {
		t.Fatalf("added region runs %s, want the running %s", added.Image, running)
	}
}

func secondClusterID(t *testing.T, f *deployFixture) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := f.pool.QueryRow(t.Context(), `SELECT id FROM clusters WHERE name = $1`, domainsSecondCluster).
		Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// deployRunningThenBuilding deploys the job's image to running, then a queued build to building. It
// returns the build's ID.
func deployRunningThenBuilding(t *testing.T, job *jobFixture, running, building string) (*buildFixture, string) {
	t.Helper()
	deploy := func(region string, source *deploymentv1.BuildSource) {
		if _, err := deployRequest(t, job.deployFixture, &deploymentv1.CreateDeploymentRequest{
			ResourceId: job.resourceID.String(), EnvironmentId: job.envID.String(), Regions: []string{region},
			Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Job{
				Job: &deploymentv1.JobDeploymentSpec{Build: source},
			}},
		}, job.workspaceScopes...); err != nil {
			t.Fatalf("deploy to %s: %v", region, err)
		}
	}
	deploy(running, &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage})
	job.finishRollouts(t)
	f := buildFixtureFor(t, job.deployFixture)
	buildID := f.queued(t)
	deploy(building, &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &buildID})
	return f, buildID
}

// succeedAndCheck finishes the build and checks every cluster runs its image.
func succeedAndCheck(t *testing.T, f *buildFixture, buildID string, clusters ...uuid.UUID) {
	t.Helper()
	build, err := f.queries.GetBuildByID(t.Context(), uuid.MustParse(buildID))
	if err != nil {
		t.Fatal(err)
	}
	if build.Status == genDb.BuildStatusCanceled {
		t.Fatal("the build was canceled")
	}
	status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	status.ImageDigest = testImageDigest
	if err := f.agentServer().recordBuildStatus(f.ctx, f.clusterID, 0, build.ID, status); err != nil {
		t.Fatal(err)
	}
	for _, cluster := range clusters {
		var payload loco.PlacementPayload
		if err := json.Unmarshal(f.placement(t, cluster).DesiredSpec, &payload); err != nil {
			t.Fatal(err)
		}
		if image := payload.AppSpec.JobSpec.Container.Image; !strings.HasSuffix(image, "@"+testImageDigest) {
			t.Fatalf("cluster %s runs %s, want the built image", cluster, image)
		}
	}
}

func TestJobRegionAddedWhileAVersionBuildsGetsThatVersion(t *testing.T) {
	t.Parallel()
	job := newUndeployedJobFixture(t, testJobSchedule)
	job.addRegionCluster(t)
	f, buildID := deployRunningThenBuilding(t, job, testRegion, testRegion)

	addJobRegion(t, job)

	succeedAndCheck(t, f, buildID, job.clusterID, secondClusterID(t, job.deployFixture))
}

func TestJobSettingsEditKeepsABuildingVersion(t *testing.T) {
	t.Parallel()
	buildingRegions := map[string]string{"in another region": statusSecondRegion, "in the same region": testRegion}
	for name, building := range buildingRegions {
		t.Run(name, func(t *testing.T) {
			job := newUndeployedJobFixture(t, testJobSchedule)
			job.addRegionCluster(t)
			addJobRegion(t, job)
			f, buildID := deployRunningThenBuilding(t, job, testRegion, building)
			cluster := job.clusterID
			if building == statusSecondRegion {
				cluster = secondClusterID(t, job.deployFixture)
			}

			job.updateSettings(t, func(spec *resourcev1.JobSpec) { spec.Schedule = testNightlySchedule })

			newest := job.count(t, `SELECT count(*) FROM (SELECT build_id FROM deployments WHERE resource_id = $1
ORDER BY created_at DESC, id DESC LIMIT 1) d WHERE d.build_id IS NOT NULL`)
			if newest != 1 {
				t.Fatal("the newest version is not the copy of the building one")
			}
			succeedAndCheck(t, f, buildID, cluster)
		})
	}
}

func TestJobSettingsDropARegionWhoseFirstVersionIsBuilding(t *testing.T) {
	t.Parallel()
	job := newUndeployedJobFixture(t, testJobSchedule)
	job.addRegionCluster(t)
	addJobRegion(t, job)
	deployRunningThenBuilding(t, job, testRegion, statusSecondRegion)

	job.updateSettings(t, func(spec *resourcev1.JobSpec) { delete(spec.GetRegions(), statusSecondRegion) })

	if n := job.count(t, `SELECT count(*) FROM live_regions WHERE resource_id = $1 AND region = 'us-va-1'`); n != 0 {
		t.Fatalf("the dropped region still has %d live placements", n)
	}
}

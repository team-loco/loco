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

// storeJobRun stores args and a variable for the job, with build when it names one.
func storeJobRun(t *testing.T, job *jobFixture, build *deploymentv1.BuildSource) {
	t.Helper()
	run := &resourcev1.RunSettings{
		Build: build, Args: []string{jobStoredValue}, Env: map[string]string{buildModeKey: jobStoredValue},
	}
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
	storeJobRun(t, job, nil)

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
	second := job.addRegionCluster(t)
	deployFailedBuild(t, job)
	// An image saved while nothing runs replaces the failed build in the run settings alone.
	storeJobRun(t, job, &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage})
	image := storedRunOf(t, job.deployFixture, job.resourceID, job.envID).GetBuild().GetImage()

	addJobRegion(t, job)

	placed := job.jobSpecIn(t, second).Container
	if placed.Image != image || placed.Env[buildModeKey] != jobStoredValue ||
		!slices.Equal(placed.Args, []string{jobStoredValue}) {
		t.Fatalf("added region runs %+v, want the stored image, args and variables", placed)
	}
}

func TestJobRegionAddedBesideAFailedBuildCopiesWhatRuns(t *testing.T) {
	t.Parallel()
	job := newJobFixture(t, testJobSchedule)
	job.finishRollouts(t)
	second := job.addRegionCluster(t)
	running := job.jobSpec(t).Container.Image
	deployFailedBuild(t, job)

	addJobRegion(t, job)

	added := job.jobSpecIn(t, second).Container
	if added.Image != running {
		t.Fatalf("added region runs %s, want the running %s", added.Image, running)
	}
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
	second := job.addRegionCluster(t)
	f, buildID := deployRunningThenBuilding(t, job, testRegion, testRegion)

	addJobRegion(t, job)

	succeedAndCheck(t, f, buildID, job.clusterID, second)
}

func TestJobSettingsEditKeepsAVersionBuildingInAnotherRegion(t *testing.T) {
	t.Parallel()
	job := newUndeployedJobFixture(t, testJobSchedule)
	second := job.addRegionCluster(t)
	addJobRegion(t, job)
	f, buildID := deployRunningThenBuilding(t, job, testRegion, statusSecondRegion)

	job.updateSettings(t, func(spec *resourcev1.JobSpec) { spec.Schedule = testNightlySchedule })

	succeedAndCheck(t, f, buildID, second)
	if got := job.jobSpecIn(t, second).Schedule; got != testNightlySchedule {
		t.Fatalf("the building version's copy runs on %q, want %q", got, testNightlySchedule)
	}
}

func TestJobScheduleEditReachesWhatRunsAndWhatBuilds(t *testing.T) {
	t.Parallel()
	for name, addRegion := range map[string]bool{"schedule alone": false, "schedule and a region": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			job := newUndeployedJobFixture(t, testJobSchedule)
			second := job.addRegionCluster(t)
			f, buildID := deployRunningThenBuilding(t, job, testRegion, testRegion)
			running := job.jobSpec(t).Container.Image
			clusters := []uuid.UUID{job.clusterID}

			job.updateSettings(t, func(spec *resourcev1.JobSpec) {
				spec.Schedule = testNightlySchedule
				if addRegion {
					clusters = append(clusters, second)
					spec.Regions[statusSecondRegion] = &resourcev1.RegionTarget{
						Enabled: true, Cpu: testRegionCPU, Memory: testRegionMemory,
					}
				}
			})

			placed := job.jobSpec(t)
			if placed.Schedule != testNightlySchedule || placed.Container.Image != running {
				t.Fatalf("the running placement runs %s on %q, want %s on %q",
					placed.Container.Image, placed.Schedule, running, testNightlySchedule)
			}
			if replaced := job.count(t, `SELECT count(*) FROM deployment_regions dr
JOIN deployments old ON old.id = dr.deployment_id
JOIN deployments next ON next.id = dr.superseded_by
WHERE old.resource_id = $1 AND old.status = 'canceled' AND next.status = 'building'
  AND next.build_id = old.build_id`); replaced != 1 {
				t.Fatalf("building versions replaced by their copy = %d, want 1", replaced)
			}
			job.finishRollouts(t)
			succeedAndCheck(t, f, buildID, clusters...)
			for _, cluster := range clusters {
				if got := job.jobSpecIn(t, cluster).Schedule; got != testNightlySchedule {
					t.Fatalf("the built version runs on %q, want %q", got, testNightlySchedule)
				}
			}
			job.finishRollouts(t)
			if live := job.count(t, `SELECT count(*) FROM deployments
WHERE resource_id = $1 AND status NOT IN ('superseded', 'canceled')`); live != len(clusters) {
				t.Fatalf("deployments still live = %d, want one in each of %d regions", live, len(clusters))
			}
		})
	}
}

func TestJobSettingsEditLeavesTheRunningVersionWhenTheBuildFails(t *testing.T) {
	t.Parallel()
	job := newUndeployedJobFixture(t, testJobSchedule)
	f, buildID := deployRunningThenBuilding(t, job, testRegion, testRegion)
	running := job.jobSpec(t).Container.Image

	job.updateSettings(t, func(spec *resourcev1.JobSpec) { spec.Schedule = testNightlySchedule })
	status := buildStatus(buildID, agentv1.BuildPhase_BUILD_PHASE_FAILED)
	if err := f.agentServer().recordBuildStatus(f.ctx, f.clusterID, 0, uuid.MustParse(buildID), status); err != nil {
		t.Fatal(err)
	}

	build, err := f.queries.GetBuildByID(t.Context(), uuid.MustParse(buildID))
	if err != nil {
		t.Fatal(err)
	}
	if build.Status != genDb.BuildStatusFailed {
		t.Fatalf("the build is %s, want failed", build.Status)
	}
	placed := job.jobSpec(t)
	if placed.Schedule != testNightlySchedule || placed.Container.Image != running {
		t.Fatalf("the region runs %s on %q, want %s on %q",
			placed.Container.Image, placed.Schedule, running, testNightlySchedule)
	}
}

func TestRemovingAJobRegionStopsTheVersionBuildingForIt(t *testing.T) {
	t.Parallel()
	for name, running := range map[string]string{"first version": statusSecondRegion, "newer version": testRegion} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			job := newUndeployedJobFixture(t, testJobSchedule)
			job.addRegionCluster(t)
			addJobRegion(t, job)
			f, buildID := deployRunningThenBuilding(t, job, running, testRegion)

			job.updateSettings(t, func(spec *resourcev1.JobSpec) { delete(spec.GetRegions(), testRegion) })
			succeedAndCheck(t, f, buildID)

			if placement := job.placement(t, job.clusterID); !placement.DesiredDeleted {
				t.Fatalf("the removed region runs %s", placement.DesiredSpec)
			}
			if live := job.count(t, `SELECT count(*) FROM deployment_regions dr
JOIN deployments d ON d.id = dr.deployment_id
WHERE d.resource_id = $1 AND dr.region = '`+testRegion+`' AND dr.status <> 'canceled'`); live != 0 {
				t.Fatalf("versions still in the removed region = %d, want none", live)
			}
		})
	}
}

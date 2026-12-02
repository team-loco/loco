package service

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/converter"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const testNightlySchedule = "0 3 * * *"

func (f *jobFixture) settings(t *testing.T) (*resourcev1.JobSpec, int64) {
	t.Helper()
	config, err := f.queries.GetResourceEnvironment(f.ctx, genDb.GetResourceEnvironmentParams{
		ResourceID: f.resourceID, EnvironmentID: f.envID,
	})
	if err != nil {
		t.Fatalf("get settings: %v", err)
	}
	spec, err := converter.DeserializeResourceSpec(config.Spec, genDb.ResourceTypeJob)
	if err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	return spec.GetJob(), config.Revision
}

func (f *jobFixture) updateSettings(t *testing.T, change func(*resourcev1.JobSpec)) {
	t.Helper()
	spec, revision := f.settings(t)
	change(spec)
	if _, err := f.resources.UpdateResource(f.ctx, &resourcev1.UpdateResourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Revision: revision, Job: spec,
	}); err != nil {
		t.Fatalf("update job settings: %v", err)
	}
}

func (f *jobFixture) jobSpecIn(t *testing.T, clusterID uuid.UUID) *locoControllerV1.JobSpec {
	t.Helper()
	var payload locoControllerV1.PlacementPayload
	if err := json.Unmarshal(f.placement(t, clusterID).DesiredSpec, &payload); err != nil {
		t.Fatalf("decode desired spec: %v", err)
	}
	return payload.AppSpec.JobSpec
}

func TestJobSettingsEditSurvivesAnImageOnlyDeploy(t *testing.T) {
	t.Parallel()
	f := newJobFixture(t, testJobSchedule)
	f.updateSettings(t, func(spec *resourcev1.JobSpec) { spec.Schedule = testNightlySchedule })
	if got := f.jobSpec(t).Schedule; got != testNightlySchedule {
		t.Fatalf("placed schedule after the edit = %q, want %q", got, testNightlySchedule)
	}
	f.deployJob(t, &deploymentv1.JobDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
	})
	if got := f.jobSpec(t).Schedule; got != testNightlySchedule {
		t.Fatalf("placed schedule after an image-only deploy = %q, want the edited %q", got, testNightlySchedule)
	}
	if spec, _ := f.settings(t); spec.GetSchedule() != testNightlySchedule {
		t.Fatalf("stored schedule = %q, want %q", spec.GetSchedule(), testNightlySchedule)
	}
}

func TestJobDeployWritesItsScheduleIntoTheSettings(t *testing.T) {
	t.Parallel()
	for _, schedule := range []string{testNightlySchedule, ""} {
		t.Run(schedule, func(t *testing.T) {
			f := newJobFixture(t, testJobSchedule)
			f.deployJob(t, &deploymentv1.JobDeploymentSpec{
				Build:    &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
				Schedule: &schedule,
			})
			if spec, _ := f.settings(t); spec.GetSchedule() != schedule {
				t.Fatalf("stored schedule after a deploy = %q, want %q", spec.GetSchedule(), schedule)
			}
			if got := f.jobSpec(t).Schedule; got != schedule {
				t.Fatalf("placed schedule after a deploy = %q, want %q", got, schedule)
			}
		})
	}
}

func TestJobSettingsAddAndRemoveRegions(t *testing.T) {
	t.Parallel()
	f := newJobFixture(t, testJobSchedule)
	dbtest.SeedRegion(t, f.pool, otherRegion)
	var east uuid.UUID
	if err := f.pool.QueryRow(f.ctx, `
INSERT INTO clusters (platforms, name, region, provider, is_active, is_default)
VALUES (ARRAY['linux/amd64'], 'c3', $1, 'kind', true, true) RETURNING id`, otherRegion).Scan(&east); err != nil {
		t.Fatalf("seed cluster: %v", err)
	}
	enrollTestCluster(t, f.pool, east)
	setHeartbeats(t, f.pool, time.Now(), clusterHealthHealthy, east)

	f.updateSettings(t, func(spec *resourcev1.JobSpec) {
		spec.Regions[otherRegion] = &resourcev1.RegionTarget{
			Enabled: true,
			Cpu:     testRegionCPU,
			Memory:  testRegionMemory,
		}
	})
	f.deployJob(t, &deploymentv1.JobDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
	})
	if f.jobSpecIn(t, east) == nil {
		t.Fatal("the added region has no job placement after the next deploy")
	}

	f.updateSettings(t, func(spec *resourcev1.JobSpec) { delete(spec.GetRegions(), testRegion) })
	if !f.placement(t, f.clusterID).DesiredDeleted {
		t.Fatal("the removed region still runs the job")
	}
	if f.jobSpecIn(t, east) == nil {
		t.Fatal("the remaining region lost its placement")
	}
}

func TestJobSettingsRefuseAStaleRevision(t *testing.T) {
	t.Parallel()
	f := newJobFixture(t, testJobSchedule)
	spec, revision := f.settings(t)
	_, err := f.resources.UpdateResource(f.ctx, &resourcev1.UpdateResourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Revision: revision - 1,
		Job: proto.CloneOf(spec),
	})
	wantCode(t, err, connect.CodeFailedPrecondition)
}

func TestPausingThroughSettingsCancelsQueuedRuns(t *testing.T) {
	t.Parallel()
	f := newJobFixture(t, testJobSchedule)
	queued := f.trigger(t)
	f.updateSettings(t, func(spec *resourcev1.JobSpec) { spec.Paused = true })
	if got := f.jobSpec(t); !got.Suspend || len(got.CancelRunIDs) != 1 || got.CancelRunIDs[0] != queued.GetId() {
		t.Fatalf("job spec after pausing through settings = %+v, want suspended with the queued run canceled", got)
	}
}

func TestJobSettingsRefuseALocoYAMLManagedJob(t *testing.T) {
	t.Parallel()
	f := newJobFixture(t, testJobSchedule)
	if _, err := f.pool.Exec(f.ctx, `UPDATE resources SET partial = 'jobs' WHERE id = $1`, f.resourceID); err != nil {
		t.Fatal(err)
	}
	spec, revision := f.settings(t)
	_, err := f.resources.UpdateResource(f.ctx, &resourcev1.UpdateResourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Revision: revision, Job: spec,
	})
	wantCode(t, err, connect.CodeFailedPrecondition)
}

func TestManualJobRunNowAndScheduleChanges(t *testing.T) {
	t.Parallel()
	f := newJobFixture(t, "")
	if spec := f.jobSpec(t); spec.Schedule != "" {
		t.Fatalf("manual schedule = %q", spec.Schedule)
	}
	spec, revision := f.settings(t)
	spec.TimeZone = "Not/AZone"
	_, err := f.resources.UpdateResource(f.ctx, &resourcev1.UpdateResourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Revision: revision, Job: spec,
	})
	wantCode(t, err, connect.CodeInvalidArgument)
	var count int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM job_runs WHERE resource_id=$1", f.resourceID).
		Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("unrequested runs = %d", count)
	}
	run := f.trigger(t)
	if got := f.jobSpec(t).ManualRuns; !slices.Contains(got, run.GetId()) {
		t.Fatalf("manual requests = %v", got)
	}
	f.updateSettings(t, func(spec *resourcev1.JobSpec) { spec.Schedule = testNightlySchedule })
	if got := f.jobSpec(t).Schedule; got != testNightlySchedule {
		t.Fatalf("schedule = %q", got)
	}
	f.updateSettings(t, func(spec *resourcev1.JobSpec) { spec.Schedule = "" })
	if got := f.jobSpec(t).Schedule; got != "" {
		t.Fatalf("manual schedule = %q", got)
	}
	f.deployJob(
		t,
		&deploymentv1.JobDeploymentSpec{
			Build: &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
		},
	)
	if got := f.jobSpec(t).Schedule; got != "" {
		t.Fatalf("redeployed manual schedule = %q", got)
	}
}

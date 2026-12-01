package service

import (
	"encoding/json"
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

func (f *cronJobFixture) settings(t *testing.T) (*resourcev1.CronSpec, int64) {
	t.Helper()
	config, err := f.queries.GetResourceEnvironment(f.ctx, genDb.GetResourceEnvironmentParams{
		ResourceID: f.resourceID, EnvironmentID: f.envID,
	})
	if err != nil {
		t.Fatalf("get settings: %v", err)
	}
	spec, err := converter.DeserializeResourceSpec(config.Spec, genDb.ResourceTypeCron)
	if err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	return spec.GetCron(), config.Revision
}

func (f *cronJobFixture) updateSettings(t *testing.T, change func(*resourcev1.CronSpec)) {
	t.Helper()
	spec, revision := f.settings(t)
	change(spec)
	if _, err := f.resources.UpdateResource(f.ctx, &resourcev1.UpdateResourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Revision: revision, Cron: spec,
	}); err != nil {
		t.Fatalf("update cron settings: %v", err)
	}
}

func (f *cronJobFixture) cronSpecIn(t *testing.T, clusterID uuid.UUID) *locoControllerV1.CronSpec {
	t.Helper()
	var payload locoControllerV1.PlacementPayload
	if err := json.Unmarshal(f.placement(t, clusterID).DesiredSpec, &payload); err != nil {
		t.Fatalf("decode desired spec: %v", err)
	}
	return payload.AppSpec.CronSpec
}

func TestCronSettingsEditSurvivesAnImageOnlyDeploy(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	f.updateSettings(t, func(spec *resourcev1.CronSpec) { spec.Schedule = testNightlySchedule })
	if got := f.cronSpec(t).Schedule; got != testNightlySchedule {
		t.Fatalf("placed schedule after the edit = %q, want %q", got, testNightlySchedule)
	}
	f.deployCron(t, &deploymentv1.CronDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
	})
	if got := f.cronSpec(t).Schedule; got != testNightlySchedule {
		t.Fatalf("placed schedule after an image-only deploy = %q, want the edited %q", got, testNightlySchedule)
	}
	if spec, _ := f.settings(t); spec.GetSchedule() != testNightlySchedule {
		t.Fatalf("stored schedule = %q, want %q", spec.GetSchedule(), testNightlySchedule)
	}
}

func TestCronDeployWritesItsScheduleIntoTheSettings(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	f.deployCron(t, &deploymentv1.CronDeploymentSpec{
		Build:    &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
		Schedule: testNightlySchedule,
	})
	if spec, _ := f.settings(t); spec.GetSchedule() != testNightlySchedule {
		t.Fatalf("stored schedule after a deploy = %q, want %q", spec.GetSchedule(), testNightlySchedule)
	}
}

func TestCronSettingsAddAndRemoveRegions(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	dbtest.SeedRegion(t, f.pool, otherRegion)
	var east uuid.UUID
	if err := f.pool.QueryRow(f.ctx, `
INSERT INTO clusters (platforms, name, region, provider, is_active, is_default)
VALUES (ARRAY['linux/amd64'], 'c3', $1, 'kind', true, true) RETURNING id`, otherRegion).Scan(&east); err != nil {
		t.Fatalf("seed cluster: %v", err)
	}
	enrollTestCluster(t, f.pool, east)
	setHeartbeats(t, f.pool, time.Now(), clusterHealthHealthy, east)

	f.updateSettings(t, func(spec *resourcev1.CronSpec) {
		spec.Regions[otherRegion] = &resourcev1.RegionTarget{
			Enabled: true,
			Cpu:     testRegionCPU,
			Memory:  testRegionMemory,
		}
	})
	f.deployCron(t, &deploymentv1.CronDeploymentSpec{
		Build: &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
	})
	if f.cronSpecIn(t, east) == nil {
		t.Fatal("the added region has no cron placement after the next deploy")
	}

	f.updateSettings(t, func(spec *resourcev1.CronSpec) { delete(spec.GetRegions(), testRegion) })
	if !f.placement(t, f.clusterID).DesiredDeleted {
		t.Fatal("the removed region still runs the job")
	}
	if f.cronSpecIn(t, east) == nil {
		t.Fatal("the remaining region lost its placement")
	}
}

func TestCronSettingsRefuseAStaleRevision(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	spec, revision := f.settings(t)
	_, err := f.resources.UpdateResource(f.ctx, &resourcev1.UpdateResourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Revision: revision - 1,
		Cron: proto.CloneOf(spec),
	})
	wantCode(t, err, connect.CodeFailedPrecondition)
}

func TestPausingThroughSettingsCancelsQueuedRuns(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	queued := f.trigger(t)
	f.updateSettings(t, func(spec *resourcev1.CronSpec) { spec.Paused = true })
	if got := f.cronSpec(t); !got.Suspend || len(got.CancelRunIDs) != 1 || got.CancelRunIDs[0] != queued.GetId() {
		t.Fatalf("cron spec after pausing through settings = %+v, want suspended with the queued run canceled", got)
	}
}

func TestCronSettingsRefuseALocoYAMLManagedJob(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	if _, err := f.pool.Exec(f.ctx, `UPDATE resources SET partial = 'jobs' WHERE id = $1`, f.resourceID); err != nil {
		t.Fatal(err)
	}
	spec, revision := f.settings(t)
	_, err := f.resources.UpdateResource(f.ctx, &resourcev1.UpdateResourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Revision: revision, Cron: spec,
	})
	wantCode(t, err, connect.CodeFailedPrecondition)
}

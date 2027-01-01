package service

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// wantHeld checks that an older version of the fixture's service or job keeps the volume from every
// other use.
func (f *volumeFixture) wantHeld(t *testing.T, state string) {
	t.Helper()
	user := f.environment(t).GetVolume().GetUsedBy()
	if user.GetResourceId() != f.resourceID.String() || !user.GetDetached() {
		t.Errorf("%s: the volume is used by %v, want the detached service or job", state, user)
	}
	if _, err := f.deleteVolume(t, testVolumeSlug, false); !errors.Is(err, errVolumeHeld) {
		t.Errorf("%s: delete = %v, want %v", state, err, errVolumeHeld)
	}
	if err := f.attachRival(t); !errors.Is(err, errVolumeHeld) {
		t.Errorf("%s: attach to another service = %v, want %v", state, err, errVolumeHeld)
	}
}

// wantFree checks that nothing holds the volume by attaching it to another service and deleting it.
func (f *volumeFixture) wantFree(t *testing.T, state string) {
	t.Helper()
	if user := f.environment(t).GetVolume().GetUsedBy(); user != nil {
		t.Errorf("%s: the volume is used by %v, want nothing", state, user)
	}
	if err := f.attachRival(t); err != nil {
		t.Errorf("%s: attach to another service: %v", state, err)
	}
	f.exec(t, "DELETE FROM volume_mounts")
	if _, err := f.deleteVolume(t, testVolumeSlug, false); err != nil {
		t.Errorf("%s: delete: %v", state, err)
	}
}

// attachRival saves the volume in the settings of another service, which runs nowhere.
func (f *volumeFixture) attachRival(t *testing.T) error {
	t.Helper()
	const slug = "rival"
	var rival uuid.UUID
	if err := f.pool.QueryRow(t.Context(), "SELECT id FROM resources WHERE slug = $1", slug).Scan(&rival); err != nil {
		rival = f.addService(t, slug)
		f.exec(t, "UPDATE resource_environments SET spec = $2 WHERE resource_id = $1", rival, sameRegionSpec)
	}
	run := imageRun(nil)
	run.Volume = f.mount()
	config := testResourceConfiguration(t, f.queries, rival, f.envID)
	return updateAs(t, f.deployFixture, &resourcev1.UpdateResourceRequest{
		ResourceId: rival.String(), EnvironmentId: f.envID.String(), RunRevision: config.RunRevision, Run: run,
	}, f.volumeScope(), genDb.EntityScope{
		EntityType: genDb.EntityTypeResource, EntityID: rival, Scope: genDb.ScopeWrite,
	})
}

func TestADetachedVolumeIsFreeOnceTheVersionWithoutItRuns(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.runWithVolume(t)
	if err := f.saveVolume(t, nil); err != nil {
		t.Fatalf("detach: %v", err)
	}
	f.wantHeld(t, "while the new version starts")
	f.finishRollouts(t)
	f.wantFree(t, "after the new version started")
}

func TestAFailedDetachKeepsTheVolumeHeld(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.runWithVolume(t)
	if err := f.saveVolume(t, nil); err != nil {
		t.Fatalf("detach: %v", err)
	}
	failed := stoppedReport()
	failed.Stopped.Rollout = true
	f.reportStatus(t, failed)
	f.wantHeld(t, "after the new version failed")

	if _, err := f.deployMount(t, nil); err != nil {
		t.Fatal(err)
	}
	f.wantHeld(t, "while the next version starts")
	f.finishRollouts(t)
	if _, err := f.deployMount(t, nil); err != nil {
		t.Fatal(err)
	}
	f.reportStatus(t, failed)
	f.wantFree(t, "after a later version failed over to one without the volume")
}

func TestAVersionWaitingForItsBuildKeepsTheVolumeHeld(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.runWithVolume(t)
	builds := buildFixtureFor(t, f.deployFixture)
	buildID := builds.queued(t)
	if err := f.saveVolume(t, nil); err != nil {
		t.Fatalf("detach: %v", err)
	}
	service := imageService()
	service.Build = &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &buildID}
	if _, err := deployServiceIn(t, f.deployFixture, service, f.envID); err != nil {
		t.Fatal(err)
	}
	f.wantHeld(t, "while the new version builds")
	builds.report(t, buildID, agentv1.BuildPhase_BUILD_PHASE_FAILED)
	f.wantHeld(t, "after the build failed")
}

func TestAVersionThatStartedAndThenFailedLeavesTheVolumeFree(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.runWithVolume(t)
	if err := f.saveVolume(t, nil); err != nil {
		t.Fatalf("detach: %v", err)
	}
	f.finishRollouts(t)
	f.reportStatus(t, stoppedReport())
	f.wantFree(t, "after the version without the volume started and failed")
}

// enableRegion saves whether the service runs in the fixture's region.
func (f *volumeFixture) enableRegion(t *testing.T, enabled bool) {
	t.Helper()
	targets, revision := regionTargets(t, f.deployFixture)
	targets[testRegion].Enabled = enabled
	if _, err := f.resources.UpdateResource(f.as(t, genDb.ScopeWrite), &resourcev1.UpdateResourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Revision: revision,
		Regions: &resourcev1.RegionTargets{Targets: targets},
	}); err != nil {
		t.Fatal(err)
	}
}

// confirmRemoval has the cluster confirm that it removed the service.
func (f *volumeFixture) confirmRemoval(t *testing.T) {
	t.Helper()
	placement := f.placement(t, f.clusterID)
	if _, err := f.queries.DeleteAppliedPlacement(t.Context(), genDb.DeleteAppliedPlacementParams{
		ID: placement.ID, ClusterID: f.clusterID, DesiredRevision: placement.DesiredRevision,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAConfirmedRemovalFreesTheVolumeForGood(t *testing.T) {
	t.Parallel()
	for name, building := range map[string]bool{"public image": false, "build that waits": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newVolumeFixture(t)
			f.runWithVolume(t)
			f.enableRegion(t, false)
			if err := f.saveVolume(t, nil); err != nil {
				t.Fatalf("detach: %v", err)
			}
			f.wantHeld(t, "while the cluster removes the service")
			f.enableRegion(t, true)
			service := imageService()
			if !building {
				f.confirmRemoval(t)
				if _, err := deployServiceIn(t, f.deployFixture, service, f.envID); err != nil {
					t.Fatal(err)
				}
				f.wantFree(t, "while a version placed after the removal starts")
				return
			}
			builds := buildFixtureFor(t, f.deployFixture)
			buildID := builds.queued(t)
			service.Build = &deploymentv1.BuildSource{Type: buildSourceTypeDockerfile, BuildId: &buildID}
			if _, err := deployServiceIn(t, f.deployFixture, service, f.envID); err != nil {
				t.Fatal(err)
			}
			f.confirmRemoval(t)
			builds.succeed(t, buildID)
			f.wantFree(t, "while the built version starts")
		})
	}
}

func TestTheServiceWithTheVolumeSavesWhileAnOlderVersionElsewhereHoldsIt(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.runWithVolume(t)
	if err := f.saveVolume(t, nil); err != nil {
		t.Fatalf("detach: %v", err)
	}
	if err := f.attachRival(t); !errors.Is(err, errVolumeHeld) {
		t.Fatalf("attach to another service = %v, want %v", err, errVolumeHeld)
	}
	var rival uuid.UUID
	if err := f.pool.QueryRow(t.Context(), "SELECT id FROM resources WHERE slug = 'rival'").Scan(&rival); err != nil {
		t.Fatal(err)
	}
	f.useVolume(t, rival)
	if err := f.attachRival(t); err != nil {
		t.Errorf("save the service that has the volume: %v", err)
	}
}

func TestAnUnfinishedJobRunKeepsTheVolumeHeld(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.markClustersHealthy(t)
	f.useJob(t, testJobSpec())
	if err := f.deployJob(t, f.mount()); err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	f.exec(t, `
INSERT INTO job_runs (resource_id, environment_id, cluster_id, region, deployment_id, job_uid, trigger,
                      scheduled_at, outcome)
SELECT resource_id, environment_id, cluster_id, region, deployment_id, 'run', 'schedule', now(), 'running'
FROM placements WHERE resource_id = $1`, f.resourceID)
	if err := f.saveVolume(t, nil); err != nil {
		t.Fatalf("detach: %v", err)
	}
	f.finishRollouts(t)
	f.wantHeld(t, "while a run of the older version continues")
	f.exec(t, "UPDATE job_runs SET outcome = 'succeeded', finished_at = now()")
	f.exec(t, `UPDATE placements SET job_held_deployment_ids = ARRAY(SELECT deployment_id FROM job_runs)
WHERE resource_id = $1`, f.resourceID)
	f.wantHeld(t, "while the cluster has a Job of the older version")
	f.exec(t, "UPDATE placements SET job_held_deployment_ids = '{}'")
	f.wantFree(t, "after the run finished")
}

// runWithVolume runs the fixture's service with the volume until it is healthy.
func (f *volumeFixture) runWithVolume(t *testing.T) {
	t.Helper()
	seedDeployment(t, f.deployFixture, sameRegionSpec)
	if _, err := f.deployMount(t, f.mount()); err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
}

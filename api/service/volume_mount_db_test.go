package service

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/capacity"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	testVolumePath = "/var/lib/postgresql"
	testVolumeUser = 999
)

func (f *volumeFixture) mount() *deploymentv1.VolumeMount {
	return &deploymentv1.VolumeMount{
		VolumeId: f.volumeID.String(), Path: testVolumePath, User: new(int64(testVolumeUser)),
	}
}

// volumeScope lets a caller write to the fixture's volume.
func (f *volumeFixture) volumeScope() genDb.EntityScope {
	return genDb.EntityScope{EntityType: genDb.EntityTypeResource, EntityID: f.volumeID, Scope: genDb.ScopeWrite}
}

// saveVolume saves the service's run settings with the mount, nil for none.
func (f *volumeFixture) saveVolume(t *testing.T, mount *deploymentv1.VolumeMount) error {
	t.Helper()
	return f.saveVolumeAt(t, mount, runRevision(t, f.deployFixture))
}

func (f *volumeFixture) saveVolumeAt(t *testing.T, mount *deploymentv1.VolumeMount, revision int64) error {
	t.Helper()
	run := imageRun(nil)
	run.Volume = mount
	return saveRunAs(t, f.deployFixture, f.envID, run, revision, f.volumeScope())
}

// deployMount deploys the fixture's service with the mount, nil for a deploy that names no volume.
func (f *volumeFixture) deployMount(t *testing.T, mount *deploymentv1.VolumeMount) (string, error) {
	t.Helper()
	service := imageService()
	service.Volume = mount
	created, err := deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
		Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: service}},
	}, f.volumeScope())
	return created.GetDeploymentId(), err
}

// placedVolume is the volume the placement of the fixture's resource mounts.
func (f *volumeFixture) placedVolume(t *testing.T) *locoControllerV1.VolumeMount {
	t.Helper()
	var payload locoControllerV1.PlacementPayload
	if err := json.Unmarshal(f.placement(t, f.clusterID).DesiredSpec, &payload); err != nil {
		t.Fatal(err)
	}
	return payload.AppSpec.VolumeMount()
}

func (f *volumeFixture) wantPlacedVolume(t *testing.T) {
	t.Helper()
	got := f.placedVolume(t)
	if got == nil || got.VolumeID != f.volumeID.String() || got.Path != testVolumePath || *got.User != testVolumeUser {
		t.Fatalf("placed volume = %+v, want the attached one", got)
	}
}

// attachedTo is the service or job whose settings name the volume.
func (f *volumeFixture) attachedTo(t *testing.T) string {
	t.Helper()
	user := f.environment(t).GetVolume().GetUsedBy()
	if user.GetDetached() {
		return ""
	}
	return user.GetResourceSlug()
}

func TestServiceRunsOnTheClusterThatHoldsItsVolume(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	seedDeployment(t, f.deployFixture, sameRegionSpec)
	f.exec(t, "UPDATE clusters SET is_default = false WHERE id = $1", f.clusterID)
	f.exec(t, "UPDATE clusters SET is_default = true WHERE id = $1", f.otherCluster)

	if _, err := f.deployMount(t, f.mount()); err != nil {
		t.Fatalf("deploy with a volume: %v", err)
	}
	f.wantPlacedVolume(t)
	if user := f.attachedTo(t); user != planSvc {
		t.Errorf("the volume is used by %q, want the service", user)
	}
	if _, err := f.deployMount(t, nil); err != nil {
		t.Fatalf("deploy without naming the volume: %v", err)
	}
	f.wantPlacedVolume(t)

	f.exec(t, "UPDATE clusters SET is_active = false WHERE id = $1", f.clusterID)
	_, err := f.deployMount(t, nil)
	if !errors.Is(err, errVolumeCluster) {
		t.Fatalf("deploy while the volume's cluster is paused = %v, want %v", err, errVolumeCluster)
	}
}

func TestAVolumeIDInCapitalsNamesTheSameVolume(t *testing.T) {
	t.Parallel()
	capitals := func(f *volumeFixture) *deploymentv1.VolumeMount {
		mount := f.mount()
		mount.VolumeId = strings.ToUpper(mount.GetVolumeId())
		return mount
	}
	t.Run("deploy", func(t *testing.T) {
		t.Parallel()
		f := newVolumeFixture(t)
		seedDeployment(t, f.deployFixture, sameRegionSpec)
		if _, err := f.deployMount(t, capitals(f)); err != nil {
			t.Fatal(err)
		}
		f.wantPlacedVolume(t)
	})
	t.Run("settings", func(t *testing.T) {
		t.Parallel()
		f := newVolumeFixture(t)
		seedDeployment(t, f.deployFixture, sameRegionSpec)
		if err := f.saveVolume(t, capitals(f)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.deployMount(t, nil); err != nil {
			t.Fatal(err)
		}
		f.wantPlacedVolume(t)
	})
}

func TestOneOfTwoServicesAttachingAVolumeAtOnceGetsIt(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	seedDeployment(t, f.deployFixture, sameRegionSpec)
	rival := f.addService(t, "rival")
	f.exec(t, "UPDATE resource_environments SET spec = $2 WHERE resource_id = $1", rival, sameRegionSpec)

	service := imageService()
	service.Volume = f.mount()
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, id := range []uuid.UUID{f.resourceID, rival} {
		wg.Go(func() {
			_, errs[i] = deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
				ResourceId: id.String(), EnvironmentId: f.envID.String(),
				Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: service}},
			}, f.volumeScope(), genDb.EntityScope{
				EntityType: genDb.EntityTypeResource, EntityID: rival, Scope: genDb.ScopeWrite,
			})
		})
	}
	wg.Wait()
	refused := errs[0]
	if refused == nil {
		refused = errs[1]
	}
	if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(refused, errVolumeTaken) {
		t.Fatalf("deploys = %v, want one to succeed and the other refused with %v", errs, errVolumeTaken)
	}
}

func TestServiceWithAVolumeKeepsOneReplicaInTheVolumesRegion(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	dbtest.SeedRegion(t, f.pool, "us-tx-1")
	f.exec(t, "UPDATE clusters SET region = 'us-tx-1', is_default = true WHERE id = $1", f.otherCluster)
	seedDeployment(t, f.deployFixture, sameRegionSpec)
	if _, err := f.deployMount(t, f.mount()); err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)

	saveRegions := func(change func(map[string]*resourcev1.RegionTarget)) func() error {
		return func() error {
			targets, revision := regionTargets(t, f.deployFixture)
			change(targets)
			_, err := f.resources.UpdateResource(f.as(t, genDb.ScopeWrite), &resourcev1.UpdateResourceRequest{
				ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Revision: revision,
				Regions: &resourcev1.RegionTargets{Targets: targets},
			})
			return err
		}
	}
	for name, test := range map[string]struct {
		change func() error
		want   error
	}{
		"more replicas": {func() error { return scaleResource(t, f.deployFixture, 2) }, errVolumeReplicas},
		"region settings with more replicas": {
			saveRegions(func(targets map[string]*resourcev1.RegionTarget) { targets[testRegion].MaxReplicas = 2 }),
			errVolumeReplicas,
		},
		"region settings with autoscaling": {
			saveRegions(func(targets map[string]*resourcev1.RegionTarget) {
				targets[testRegion].MaxReplicas = 3
				targets[testRegion].Scalers = &deploymentv1.Scalers{Enabled: true, CpuTarget: new(int32(80))}
			}), errVolumeReplicas,
		},
		"another region": {
			saveRegions(func(targets map[string]*resourcev1.RegionTarget) {
				targets["us-tx-1"] = targets[testRegion]
			}), errVolumeRegion,
		},
		"a move to another region": {
			saveRegions(func(targets map[string]*resourcev1.RegionTarget) {
				targets["us-tx-1"] = targets[testRegion]
				delete(targets, testRegion)
			}), errVolumeRegion,
		},
		"a deploy with more replicas": {func() error {
			service := imageService()
			service.Regions = map[string]*deploymentv1.RegionDeploymentTarget{
				testRegion: {MinReplicas: new(int32(2)), MaxReplicas: new(int32(2))},
			}
			_, err := deployServiceIn(t, f.deployFixture, service, f.envID)
			return err
		}, errVolumeReplicas},
	} {
		if err := test.change(); !errors.Is(err, test.want) {
			t.Errorf("%s = %v, want %v", name, err, test.want)
		}
	}
	f.wantPlacedVolume(t)
}

func TestAttachingNeedsSettingsTheVolumeAllows(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.exec(t, `UPDATE resource_environments SET spec = $2 WHERE resource_id = $1`, f.resourceID,
		`{"regions":{"us-ca-1":{"enabled":true,"cpu":"100m","memory":"64Mi","minReplicas":2,"maxReplicas":2}}}`)
	if err := f.saveVolume(t, f.mount()); !errors.Is(err, errVolumeReplicas) {
		t.Errorf("attach to a service with two replicas = %v, want %v", err, errVolumeReplicas)
	}
	seedDeployment(t, f.deployFixture, sameRegionSpec)
	missing := f.mount()
	missing.VolumeId = f.bucketID.String()
	err := saveRunAs(t, f.deployFixture, f.envID, &resourcev1.RunSettings{Volume: missing},
		runRevision(t, f.deployFixture), genDb.EntityScope{
			EntityType: genDb.EntityTypeResource, EntityID: f.bucketID, Scope: genDb.ScopeWrite,
		})
	if !errors.Is(err, errVolumeMissing) {
		t.Errorf("attach a bucket = %v, want %v", err, errVolumeMissing)
	}
	err = saveRunAs(t, f.deployFixture, f.envID, &resourcev1.RunSettings{Volume: f.mount()},
		runRevision(t, f.deployFixture))
	if !errors.Is(err, ErrResourceNotFound) {
		t.Errorf("attach without access to the volume = %v, want %v", err, ErrResourceNotFound)
	}
	service := imageService()
	service.Volume = f.mount()
	if _, err = deployServiceIn(t, f.deployFixture, service, f.envID); !errors.Is(err, ErrResourceNotFound) {
		t.Errorf("deploy with a volume the caller cannot read = %v, want %v", err, ErrResourceNotFound)
	}
	if _, err = f.deleteVolume(t, testVolumeSlug, false); err != nil {
		t.Fatal(err)
	}
	if err = f.saveVolume(t, f.mount()); !errors.Is(err, errVolumeDeleting) {
		t.Errorf("attach a deleted volume = %v, want %v", err, errVolumeDeleting)
	}
	if _, err = f.deployMount(t, f.mount()); !errors.Is(err, errVolumeDeleting) {
		t.Errorf("deploy with a deleted volume = %v, want %v", err, errVolumeDeleting)
	}
}

func TestDeployingWithAVolumeNeedsItsRegionOn(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	seedDeployment(t, f.deployFixture, sameRegionSpec)
	f.exec(t, `UPDATE resource_environments SET spec = jsonb_set(spec, '{regions}', '{}') WHERE resource_id = $1`,
		f.resourceID)
	if _, err := f.deployMount(t, f.mount()); !errors.Is(err, errVolumeNoRegion) {
		t.Errorf("deploy with no region on = %v, want %v", err, errVolumeNoRegion)
	}
}

func TestDetachingAVolumeNeedsTheCurrentSettings(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	seedDeployment(t, f.deployFixture, sameRegionSpec)
	stale := runRevision(t, f.deployFixture)
	if _, err := f.deployMount(t, f.mount()); err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	if err := f.saveVolumeAt(t, nil, stale); !errors.Is(err, errRunRevisionMoved) {
		t.Fatalf("save settings loaded before the volume = %v, want %v", err, errRunRevisionMoved)
	}
	f.wantPlacedVolume(t)

	if err := f.saveVolume(t, nil); err != nil {
		t.Fatalf("detach: %v", err)
	}
	if user := f.attachedTo(t); user != "" {
		t.Errorf("the volume is used by %q after the detach", user)
	}
	if mounted := f.placedVolume(t); mounted != nil {
		t.Errorf("placed volume = %+v, want none", mounted)
	}
	var before, after string
	if err := f.pool.QueryRow(t.Context(), `
SELECT changes->'volume'->>'before', changes->'volume'->>'after' FROM audit_log
WHERE action = 'resource.updated' AND target_id = $1 ORDER BY seq DESC LIMIT 1`, f.resourceID,
	).Scan(&before, &after); err != nil {
		t.Fatal(err)
	}
	if before != testVolumeSlug || after != "" {
		t.Errorf("audit record = volume %q -> %q, want %s detached", before, after, testVolumeSlug)
	}
}

func TestVersionsFromBeforeAnAttachOrDetachDoNotRun(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	seedDeployment(t, f.deployFixture, sameRegionSpec)
	without, err := f.deployMount(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	with, err := f.deployMount(t, f.mount())
	if err != nil {
		t.Fatal(err)
	}
	if err = f.cancelDeployment(t, with); !errors.Is(err, errVolumeVersion) {
		t.Errorf("cancel back to the version without the volume = %v, want %v", err, errVolumeVersion)
	}
	f.finishRollouts(t)
	rollback := func(id string) error {
		_, rollbackErr := deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
			ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
			Trigger:            deploymentv1.DeploymentTrigger_DEPLOYMENT_TRIGGER_ROLLBACK,
			SourceDeploymentId: id,
		})
		return rollbackErr
	}
	if err = rollback(without); !errors.Is(err, errVolumeVersion) {
		t.Errorf("roll back to before the attach = %v, want %v", err, errVolumeVersion)
	}
	if err = rollback(with); err != nil {
		t.Errorf("roll back to a version with the volume: %v", err)
	}
	f.finishRollouts(t)
	if err = f.saveVolume(t, nil); err != nil {
		t.Fatal(err)
	}
	if err = rollback(with); !errors.Is(err, errVolumeVersion) {
		t.Errorf("roll back to before the detach = %v, want %v", err, errVolumeVersion)
	}
}

func TestRedeployOfAServiceWithAVolumeNeedsNoSpareRoom(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	seedDeployment(t, f.deployFixture, sameRegionSpec)
	if _, err := f.deployMount(t, nil); err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	f.reportRoom(t, 0)
	if _, err := f.deployMount(t, nil); !errors.Is(err, errNoRoom) {
		t.Fatalf("redeploy without a volume in a full region = %v, want %v", err, errNoRoom)
	}
	if _, err := f.deployMount(t, f.mount()); err != nil {
		t.Fatalf("attach in a full region: %v", err)
	}
	f.finishRollouts(t)
	if _, err := f.deployMount(t, nil); err != nil {
		t.Fatalf("redeploy with a volume in a full region: %v", err)
	}
}

// deployCPU deploys the fixture's service with the volume and the CPU.
func (f *volumeFixture) deployCPU(t *testing.T, cpu string) error {
	t.Helper()
	service := imageService()
	service.Volume = f.mount()
	service.Regions = map[string]*deploymentv1.RegionDeploymentTarget{testRegion: {Cpu: &cpu}}
	_, err := deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
		Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: service}},
	}, f.volumeScope())
	return err
}

// reportReplica reports the one replica of the placed version on node b.
func (f *volumeFixture) reportReplica(t *testing.T, state locoControllerV1.ReplicaState) {
	t.Helper()
	id, serving := f.placement(t, f.clusterID).DeploymentID.String(), state == locoControllerV1.ReplicaServing
	status := &agentv1.PlacementStatus{
		DeploymentId: id, Available: serving, Healthy: serving, Deployed: serving, DesiredReplicas: 1,
		Replicas: []*deploymentv1.Replica{{
			Name: "replica", Node: "b", State: string(state), DeploymentId: id, Ready: serving,
		}},
	}
	if serving {
		status.ReadyReplicas = 1
	}
	f.reportStatus(t, status)
}

// wantNodeRoom checks the CPU that is free on node b, in millicores.
func (f *volumeFixture) wantNodeRoom(t *testing.T, want int64) {
	t.Helper()
	room, err := clusterRoom(t.Context(), f.queries, f.clusterID)
	if err != nil {
		t.Fatal(err)
	}
	fits := func(cpu int64) bool { return room.FitsInPlace(testPlatform, "b", capacity.Replica{CPU: cpu}) }
	if !fits(want) || fits(want+1) {
		t.Errorf("room = %+v, want %dm free on node b", room, want)
	}
}

func TestAServiceWithAVolumeGrowsOnlyIntoRoomOnItsNode(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	seedDeployment(t, f.deployFixture, sameRegionSpec)
	if err := f.deployCPU(t, "200m"); err != nil {
		t.Fatal(err)
	}
	f.reportReplica(t, locoControllerV1.ReplicaServing)
	f.reportRoom(t, 1000, 100)
	if err := f.deployCPU(t, "400m"); !errors.Is(err, errNoRoom) {
		t.Errorf("grow past the room on the volume's node = %v, want %v", err, errNoRoom)
	}
	if err := f.deployCPU(t, "300m"); err != nil {
		t.Errorf("grow into the room the old replica leaves: %v", err)
	}
	f.wantNodeRoom(t, 0)
	f.reportRoom(t, 1000, 50)
	if err := f.deployCPU(t, "300m"); !errors.Is(err, errNoRoom) {
		t.Errorf("ask again for a size that never ran = %v, want %v", err, errNoRoom)
	}

	second := f.placement(t, f.clusterID).DeploymentID.String()
	f.reportStatus(t, &agentv1.PlacementStatus{
		DeploymentId: second, DesiredReplicas: 1,
		Replicas: []*deploymentv1.Replica{{
			Name: "waiting", State: string(locoControllerV1.ReplicaScheduling), DeploymentId: second,
		}},
	})
	f.reportRoom(t, 250)
	if err := f.deployCPU(t, "300m"); !errors.Is(err, errNoRoom) {
		t.Errorf("replace a replica without a node = %v, want %v", err, errNoRoom)
	}
	f.reportRoom(t, 300)
	if err := f.deployCPU(t, "300m"); err != nil {
		t.Errorf("replace a replica without a node where the whole size fits: %v", err)
	}
}

func TestGrowingAgainBeforeANodeReportHoldsTheWholeDifference(t *testing.T) {
	t.Parallel()
	for name, state := range map[string]locoControllerV1.ReplicaState{
		"before the replica starts": locoControllerV1.ReplicaPulling,
		"once the replica serves":   locoControllerV1.ReplicaServing,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newVolumeFixture(t)
			seedDeployment(t, f.deployFixture, sameRegionSpec)
			if err := f.deployCPU(t, "200m"); err != nil {
				t.Fatal(err)
			}
			f.reportReplica(t, locoControllerV1.ReplicaServing)
			f.reportRoom(t, 1000, 400)
			if err := f.deployCPU(t, "300m"); err != nil {
				t.Fatal(err)
			}
			f.wantNodeRoom(t, 300)
			f.reportReplica(t, state)
			if err := f.deployCPU(t, "601m"); !errors.Is(err, errNoRoom) {
				t.Errorf("grow past the node = %v, want %v", err, errNoRoom)
			}
			if err := f.deployCPU(t, "400m"); err != nil {
				t.Fatal(err)
			}
			f.wantNodeRoom(t, 200)
		})
	}
}

func TestAServiceWithAVolumeCanStopInItsRegion(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.attach(t)
	targets, revision := regionTargets(t, f.deployFixture)
	targets[testRegion].Enabled = false
	if _, err := f.resources.UpdateResource(f.as(t, genDb.ScopeWrite), &resourcev1.UpdateResourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Revision: revision,
		Regions: &resourcev1.RegionTargets{Targets: targets},
	}); err != nil {
		t.Fatalf("disable the only region: %v", err)
	}
	if user := f.attachedTo(t); user != planSvc {
		t.Errorf("the volume is used by %q, want the stopped service", user)
	}
}

func TestADeployOfAnEditedVersionKeepsTheMount(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	seedDeployment(t, f.deployFixture, sameRegionSpec)
	base, err := f.deployMount(t, f.mount())
	if err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	moved := f.mount()
	moved.Path = "/elsewhere"
	for _, test := range []struct {
		mount *deploymentv1.VolumeMount
		want  error
	}{{moved, errVolumeBase}, {f.mount(), nil}, {nil, nil}} {
		service := imageService()
		service.Volume = test.mount
		_, err = deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
			ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), BaseDeploymentId: base,
			Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: service}},
		}, f.volumeScope())
		if !errors.Is(err, test.want) {
			t.Errorf("deploy an edited version with mount %v = %v, want %v", test.mount, err, test.want)
		}
	}
	f.wantPlacedVolume(t)
}

func TestCancelingAMoveToTheVolumesClusterIsRefused(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	seedDeployment(t, f.deployFixture, sameRegionSpec)
	f.markClustersHealthy(t)
	f.exec(t, "UPDATE clusters SET is_default = false WHERE id = $1", f.clusterID)
	f.exec(t, "UPDATE clusters SET is_default = true WHERE id = $1", f.otherCluster)
	if _, err := f.deployMount(t, nil); err != nil {
		t.Fatal(err)
	}
	f.placement(t, f.otherCluster)
	f.finishRollouts(t)
	attaching, err := f.deployMount(t, f.mount())
	if err != nil {
		t.Fatal(err)
	}
	if err = f.cancelDeployment(t, attaching); !errors.Is(err, errVolumeVersion) {
		t.Errorf("cancel the attach = %v, want %v", err, errVolumeVersion)
	}
	f.wantPlacedVolume(t)
}

func TestCancelingAServicesFirstDeploymentWithAVolumeRemovesIt(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.exec(t, "UPDATE resource_environments SET spec = $2 WHERE resource_id = $1", f.resourceID, sameRegionSpec)
	first, err := f.deployMount(t, f.mount())
	if err != nil {
		t.Fatal(err)
	}
	if err = f.cancelDeployment(t, first); err != nil {
		t.Fatalf("cancel the first deployment: %v", err)
	}
	if !f.placement(t, f.clusterID).DesiredDeleted {
		t.Error("the canceled first deployment still runs")
	}
}

// useJob makes a new job the fixture's resource.
func (f *volumeFixture) useJob(t *testing.T, spec *resourcev1.JobSpec) {
	t.Helper()
	created, err := f.resources.CreateResource(f.as(t, genDb.ScopeWrite), &resourcev1.CreateResourceRequest{
		WorkspaceId: f.workspaceID(t).String(), Name: "backup", Type: resourcev1.ResourceType_RESOURCE_TYPE_JOB,
		EnvironmentId: f.envID.String(),
		Spec:          &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Job{Job: spec}},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.resourceID = uuid.MustParse(created.GetResourceId())
}

// deployJob deploys the fixture's job with the mount, nil for a deploy that names no volume.
func (f *volumeFixture) deployJob(t *testing.T, mount *deploymentv1.VolumeMount) error {
	t.Helper()
	_, err := deployRequest(t, f.deployFixture, &deploymentv1.CreateDeploymentRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
		Spec: &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Job{Job: &deploymentv1.JobDeploymentSpec{
			Build:  &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testPublicImage},
			Volume: mount,
		}}},
	}, f.volumeScope())
	return err
}

func TestJobMountsAVolume(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.markClustersHealthy(t)
	f.useJob(t, testJobSpec())
	if err := f.deployJob(t, f.mount()); err != nil {
		t.Fatalf("deploy a job with a volume: %v", err)
	}
	f.wantPlacedVolume(t)
	if err := f.deployJob(t, nil); err != nil {
		t.Fatalf("deploy the job without naming the volume: %v", err)
	}
	f.wantPlacedVolume(t)
	if err := f.saveVolume(t, nil); err != nil {
		t.Fatalf("detach from the job: %v", err)
	}
	if mounted := f.placedVolume(t); mounted != nil {
		t.Errorf("placed volume = %+v, want none", mounted)
	}
}

func TestAJobEditAfterAFailedBuildPlacesTheStoredRunWithItsVolume(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.markClustersHealthy(t)
	f.useJob(t, testJobSpec())
	f.resources.deployments = NewDeploymentServer(
		f.pool, f.queries, &fakeResolver{digest: testDigest}, testRegistryHost, testServiceDefaults(),
		testClusterSilentAfter, testMaxPlacementBytes, limits.Defaults(), nil,
	)
	job := &jobFixture{
		deployFixture: f.deployFixture, resources: f.resources, ctx: f.as(t, genDb.ScopeWrite),
		workspaceScopes: f.workspaceReadScopes(t),
	}
	deployFailedBuild(t, job)
	if err := f.saveVolume(t, f.mount()); err != nil {
		t.Fatal(err)
	}
	f.exec(t, "UPDATE clusters SET is_default = id = $1", f.otherCluster)
	job.updateSettings(t, func(spec *resourcev1.JobSpec) { spec.Schedule = testNightlySchedule })
	f.wantPlacedVolume(t)
}

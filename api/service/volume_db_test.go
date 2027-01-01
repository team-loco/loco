package service

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	testVolumeSlug     = "pgdata"
	testVolumeSize     = 10
	testVolumeQuantity = "10Gi"
)

// volumeFixture is the bucket fixture with storage for volumes on its clusters and one volume.
type volumeFixture struct {
	*bucketFixture
	volumeID uuid.UUID
}

func newVolumeFixture(t *testing.T) *volumeFixture {
	t.Helper()
	return volumeFixtureFor(t, newDeployFixture(t))
}

// volumeFixtureFor adds the bucket and the volume to the deploy fixture.
func volumeFixtureFor(t *testing.T, d *deployFixture) *volumeFixture {
	t.Helper()
	f := &volumeFixture{bucketFixture: bucketFixtureFor(t, d)}
	f.exec(t, "UPDATE clusters SET volumes = true")
	id, err := f.createVolume(t, testVolumeSlug, testVolumeSize, f.envID)
	if err != nil {
		t.Fatalf("create volume: %v", err)
	}
	f.volumeID = id
	return f
}

func (f *volumeFixture) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatal(err)
	}
}

func (f *volumeFixture) createVolume(
	t *testing.T, name string, sizeGiB int32, environmentID uuid.UUID,
) (uuid.UUID, error) {
	t.Helper()
	return f.createVolumeIn(f.as(t, genDb.ScopeWrite), f.workspaceID(t), environmentID, name, sizeGiB)
}

func (f *volumeFixture) createVolumeIn(
	ctx context.Context, workspaceID, environmentID uuid.UUID, name string, sizeGiB int32,
) (uuid.UUID, error) {
	created, err := f.resources.CreateResource(ctx, &resourcev1.CreateResourceRequest{
		WorkspaceId: workspaceID.String(), Name: name, Type: resourcev1.ResourceType_RESOURCE_TYPE_VOLUME,
		EnvironmentId: environmentID.String(),
		Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Volume{
			Volume: &deploymentv1.VolumeSpec{Region: testRegion, SizeGib: sizeGiB},
		}},
	})
	if err != nil {
		return uuid.Nil, err
	}
	return uuid.MustParse(created.GetResourceId()), nil
}

// environment is the volume's settings and state in the fixture's environment, as GetResource shows them.
func (f *volumeFixture) environment(t *testing.T) *resourcev1.ResourceEnvironment {
	t.Helper()
	got, err := f.resources.GetResource(f.as(t, genDb.ScopeRead), &resourcev1.GetResourceRequest{
		Key: &resourcev1.GetResourceRequest_ResourceId{ResourceId: f.volumeID.String()},
	})
	if err != nil {
		t.Fatalf("get volume: %v", err)
	}
	for _, environment := range got.GetResource().GetEnvironments() {
		if environment.GetEnvironmentId() == f.envID.String() {
			return environment
		}
	}
	t.Fatal("the volume has no settings in the environment")
	return nil
}

func (f *volumeFixture) grow(t *testing.T, sizeGiB int32, revision int64) error {
	t.Helper()
	_, err := f.resources.UpdateResource(f.as(t, genDb.ScopeWrite), &resourcev1.UpdateResourceRequest{
		ResourceId: f.volumeID.String(), EnvironmentId: f.envID.String(),
		VolumeSizeGib: &sizeGiB, Revision: revision,
	})
	return err
}

func (f *volumeFixture) deleteVolume(t *testing.T, confirm string, skip bool) (*time.Time, error) {
	t.Helper()
	deleted, err := f.resources.DeleteVolume(f.as(t, genDb.ScopeAdmin), &resourcev1.DeleteVolumeRequest{
		ResourceId: f.volumeID.String(), EnvironmentId: f.envID.String(), ConfirmSlug: confirm, SkipRetention: skip,
	})
	if err != nil || deleted.GetDeleteAfter() == nil {
		return nil, err
	}
	return new(deleted.GetDeleteAfter().AsTime()), nil
}

// attach makes the fixture's service the volume's user.
func (f *volumeFixture) attach(t *testing.T) {
	t.Helper()
	seedDeployment(t, f.deployFixture, sameRegionSpec)
	if err := f.saveVolume(t, f.mount()); err != nil {
		t.Fatal(err)
	}
}

// placedSize is the size the volume's placement on the cluster carries.
func (f *volumeFixture) placedSize(t *testing.T, clusterID uuid.UUID) string {
	t.Helper()
	return f.placedVolumeSpec(t, clusterID).Size
}

func (f *volumeFixture) placedVolumeSpec(t *testing.T, clusterID uuid.UUID) *locoControllerV1.VolumeSpec {
	t.Helper()
	placement, err := f.queries.GetResourceEnvironmentPlacement(
		t.Context(),
		genDb.GetResourceEnvironmentPlacementParams{
			ResourceID: f.volumeID, EnvironmentID: f.envID, ClusterID: clusterID,
		},
	)
	if err != nil {
		t.Fatalf("volume placement: %v", err)
	}
	var payload locoControllerV1.PlacementPayload
	if err = json.Unmarshal(placement.DesiredSpec, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.AppSpec.Type != locoControllerV1.ResourceTypeVolume || payload.AppSpec.Disk != "" {
		t.Fatalf("placement = %+v, want a volume without a disk", payload.AppSpec)
	}
	if err = payload.AppSpec.VolumeSpec.Validate(); err != nil {
		t.Fatalf("placed volume: %v", err)
	}
	return payload.AppSpec.VolumeSpec
}

func (f *volumeFixture) resourceExists(t *testing.T) bool {
	t.Helper()
	var exists bool
	if err := f.pool.QueryRow(
		t.Context(), "SELECT EXISTS (SELECT 1 FROM resources WHERE id = $1)", f.volumeID,
	).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

func wantDetail(t *testing.T, err error, code connect.Code, details ...string) {
	t.Helper()
	wantCode(t, err, code)
	for _, detail := range details {
		if !strings.Contains(err.Error(), detail) {
			t.Errorf("error %q does not name %q", err, detail)
		}
	}
}

func TestCreatedVolumeIsPlacedAtItsSize(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	if size := f.placedSize(t, f.clusterID); size != testVolumeQuantity {
		t.Errorf("placed size = %s, want 10Gi", size)
	}
	environment := f.environment(t)
	if spec := environment.GetSpec().
		GetVolume(); spec.GetRegion() != testRegion ||
		spec.GetSizeGib() != testVolumeSize {
		t.Errorf("volume = %v, want %d GiB in %s", spec, testVolumeSize, testRegion)
	}
	if environment.GetVolume() == nil || environment.GetVolume().GetUsedBy() != nil {
		t.Errorf("volume state = %v, want one that nothing uses", environment.GetVolume())
	}
}

func TestVolumeIsRefusedWhereItCannotFit(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	for name, test := range map[string]struct {
		cluster string
		detail  []string
	}{
		"no storage": {"volumes = false", []string{testRegion}},
		"full":       {"volume_largest_free_bytes = 0", []string{testRegion, "0 GiB more"}},
		"too little": {"volume_largest_free_bytes = 3::bigint << 30", []string{testRegion, "3 GiB more"}},
	} {
		f.exec(t, "UPDATE clusters SET volumes = true, volume_largest_free_bytes = NULL")
		f.exec(t, "UPDATE clusters SET "+test.cluster)
		_, err := f.createVolume(t, "other", 4, f.envID)
		wantDetail(t, err, connect.CodeFailedPrecondition, test.detail...)
		err = f.grow(t, testVolumeSize+4, f.environment(t).GetRevision())
		if t.Failed() || err == nil {
			t.Fatalf("%s: create and grow = %v", name, err)
		}
		wantDetail(t, err, connect.CodeFailedPrecondition, test.detail...)
	}
	f.exec(t, "UPDATE clusters SET volumes = true, volume_largest_free_bytes = 4::bigint << 30")
	if _, err := f.createVolume(t, "other", 4, f.envID); err != nil {
		t.Errorf("create a volume of exactly the room left: %v", err)
	}
}

func TestGrowingAVolumeStaysOnTheClusterThatHoldsIt(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	revision := f.environment(t).GetRevision()
	// Deploys to the region go to the other cluster, which has no room.
	f.exec(t, "UPDATE clusters SET is_default = false, is_active = false WHERE id = $1", f.clusterID)
	f.exec(t, "UPDATE clusters SET is_default = true, volume_largest_free_bytes = 0 WHERE id = $1", f.otherCluster)

	if err := f.grow(t, 20, revision); err != nil {
		t.Fatalf("grow: %v", err)
	}
	if size := f.placedSize(t, f.clusterID); size != "20Gi" {
		t.Errorf("placed size = %s, want 20Gi", size)
	}
	wantCode(t, f.grow(t, 30, revision), errResourceRevisionMoved.Code())
	current := f.environment(t).GetRevision()
	wantDetail(t, f.grow(t, 19, current), connect.CodeInvalidArgument, testVolumeSlug, "20 GiB")
	if err := f.grow(t, 20, current); err != nil {
		t.Errorf("save the same size: %v", err)
	}
	if size := f.environment(t).GetSpec().GetVolume().GetSizeGib(); size != 20 {
		t.Errorf("size = %d, want 20", size)
	}
}

func TestAVolumeSaysWhatIsWrongWithItsDisk(t *testing.T) {
	t.Parallel()
	const (
		degraded    = resourcev1.ResourceStatus_RESOURCE_STATUS_DEGRADED
		unavailable = resourcev1.ResourceStatus_RESOURCE_STATUS_UNAVAILABLE
		nodeGone    = "the node that holds the disk is gone, so the disk cannot grow to 20Gi"
		keeps       = "; it keeps its current size and its data, and Loco keeps trying"
	)
	for name, test := range map[string]struct {
		grows  bool
		detail string
		want   resourcev1.ResourceStatus
	}{
		"grow refused":      {true, "the region's storage could not grow the disk to 20Gi" + keeps, degraded},
		"no room to grow":   {true, "the node that holds the disk has no room to grow it to 20Gi" + keeps, degraded},
		"node gone":         {true, nodeGone + keeps, degraded},
		"disk not created":  {false, "the region's storage could not create the disk; Loco keeps trying", unavailable},
		"no room to create": {false, "no node in this region has room for a 10Gi disk", unavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newVolumeFixture(t)
			f.markClustersHealthy(t)
			if test.grows {
				f.reportDisk(
					t,
					&agentv1.PlacementStatus{Available: true, Healthy: true, Deployed: true, ReadyReplicas: 1},
				)
				if err := f.grow(t, 20, f.environment(t).GetRevision()); err != nil {
					t.Fatal(err)
				}
			}
			report := &agentv1.PlacementStatus{
				Problem: &agentv1.ProblemReport{
					Reason: string(locoControllerV1.ProblemVolumeNotReady), Detail: test.detail,
				},
			}
			if test.grows {
				report.Available, report.ReadyReplicas = true, 1
			}
			f.reportDisk(t, report)
			f.wantVolumeStatus(t, test.want, test.detail)
			f.reportDisk(t, &agentv1.PlacementStatus{Available: true, Healthy: true, Deployed: true, ReadyReplicas: 1})
			f.wantVolumeStatus(t, resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY, "")
		})
	}
}

func TestADeletedVolumeReadsAsBeingDeletedUntilItIsRestored(t *testing.T) {
	t.Parallel()
	const reports = "cluster reports"
	for name, statement := range map[string]string{
		reports:                  "UPDATE cluster_heartbeats SET last_heartbeat = now()",
		"cluster silent":         "UPDATE cluster_heartbeats SET last_heartbeat = now() - interval '3 days'",
		"cluster never reported": "DELETE FROM cluster_heartbeats",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newVolumeFixture(t)
			f.markClustersHealthy(t)
			f.reportDisk(t, &agentv1.PlacementStatus{Available: true, Healthy: true, Deployed: true, ReadyReplicas: 1})
			f.exec(t, statement)
			f.ageStatus(t)
			if _, err := f.deleteVolume(t, testVolumeSlug, false); err != nil {
				t.Fatal(err)
			}
			f.wantStatusSinceNow(t, resourcev1.ResourceStatus_RESOURCE_STATUS_DELETING)
			if name != reports {
				return
			}
			f.ageStatus(t)
			if err := f.restoreVolume(t); err != nil {
				t.Fatal(err)
			}
			f.wantStatusSinceNow(t, resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY)
			f.wantVolumeStatus(t, resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY, "")
		})
	}
}

func TestADeletedVolumeRaisesNoProblemButSaysWhatIsWrong(t *testing.T) {
	t.Parallel()
	const detail = "no node in this region has room for a 10Gi disk"
	f := newVolumeFixture(t)
	f.markClustersHealthy(t)
	failing := &agentv1.PlacementStatus{
		Problem: &agentv1.ProblemReport{Reason: string(locoControllerV1.ProblemVolumeNotReady), Detail: detail},
	}
	if _, err := f.deleteVolume(t, testVolumeSlug, false); err != nil {
		t.Fatal(err)
	}
	f.reportDisk(t, failing)
	f.wantVolumeStatus(t, resourcev1.ResourceStatus_RESOURCE_STATUS_DELETING, detail)
	f.wantProblems(t, "while the volume is being deleted", 0)

	if err := f.restoreVolume(t); err != nil {
		t.Fatal(err)
	}
	f.reportDisk(t, failing)
	f.wantVolumeStatus(t, resourcev1.ResourceStatus_RESOURCE_STATUS_UNAVAILABLE, detail)
	f.wantProblems(t, "after the restore", 1)
}

func TestADeletedVolumeRaisesNoFailure(t *testing.T) {
	t.Parallel()
	for name, deleting := range map[string]bool{"kept": false, "being deleted": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newVolumeFixture(t)
			f.markClustersHealthy(t)
			if deleting {
				if _, err := f.deleteVolume(t, testVolumeSlug, false); err != nil {
					t.Fatal(err)
				}
			}
			f.reportDisk(t, &agentv1.PlacementStatus{Stopped: &agentv1.StoppedRevision{
				Reason: agentv1.StopReason_STOP_REASON_DEPLOY_TIMEOUT,
			}})
			want := 1
			if deleting {
				want = 0
			}
			if got := f.events(t, events.DeploymentFailed); got != want {
				t.Errorf("%d failures raised, want %d", got, want)
			}
			if got := len(f.problems(t)); got != want {
				t.Errorf("%d problems listed, want %d", got, want)
			}
		})
	}
}

func (f *volumeFixture) restoreVolume(t *testing.T) error {
	t.Helper()
	_, err := f.resources.RestoreVolume(f.as(t, genDb.ScopeWrite), &resourcev1.RestoreVolumeRequest{
		ResourceId: f.volumeID.String(), EnvironmentId: f.envID.String(),
	})
	return err
}

// ageStatus makes the volume's status and its last report a day old.
func (f *volumeFixture) ageStatus(t *testing.T) {
	t.Helper()
	f.exec(t, "UPDATE placements SET region_transition_at = now() - interval '1 day', "+
		"status_updated_at = now() - interval '1 day'")
}

// wantStatusSinceNow checks that the volume entered the status within the last hour.
func (f *volumeFixture) wantStatusSinceNow(t *testing.T, want resourcev1.ResourceStatus) {
	t.Helper()
	got, err := f.resources.GetResource(f.as(t, genDb.ScopeRead), &resourcev1.GetResourceRequest{
		Key: &resourcev1.GetResourceRequest_ResourceId{ResourceId: f.volumeID.String()},
	})
	if err != nil {
		t.Fatal(err)
	}
	status := got.GetResource().GetEnvironmentStatuses()[0]
	since := status.GetStatusSince()
	if status.GetStatus() != want || since == nil || time.Since(since.AsTime()) > time.Hour {
		t.Errorf("volume is %v since %v, want %v since a moment ago", status.GetStatus(), since, want)
	}
}

func (f *volumeFixture) problems(t *testing.T) []*resourcev1.ResourceProblem {
	t.Helper()
	listed, err := f.resources.ListEnvironmentProblems(
		f.as(t, genDb.ScopeRead), &resourcev1.ListEnvironmentProblemsRequest{
			WorkspaceId: f.workspaceID(t).String(), EnvironmentId: f.envID.String(),
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return listed.GetProblems()
}

// wantProblems checks how many problems the environment lists and how many events report one.
func (f *volumeFixture) wantProblems(t *testing.T, when string, want int) {
	t.Helper()
	if got := len(f.problems(t)); got != want {
		t.Errorf("%s: %d problems listed, want %d", when, got, want)
	}
	if got := f.events(t, events.ResourceDegraded); got != want {
		t.Errorf("%s: %d problems raised, want %d", when, got, want)
	}
}

// events counts the events of kind.
func (f *volumeFixture) events(t *testing.T, kind string) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(t.Context(), "SELECT count(*) FROM events WHERE type = $1", kind).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// volumePlacement is the volume's placement on the cluster that holds it.
func (f *volumeFixture) volumePlacement(t *testing.T) genDb.Placement {
	t.Helper()
	placement, err := f.queries.GetResourceEnvironmentPlacement(
		t.Context(),
		genDb.GetResourceEnvironmentPlacementParams{
			ResourceID: f.volumeID, EnvironmentID: f.envID, ClusterID: f.clusterID,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return placement
}

// reportDisk records what the cluster says about the volume's disk.
func (f *volumeFixture) reportDisk(t *testing.T, report *agentv1.PlacementStatus) {
	t.Helper()
	f.reportDiskOf(t, f.volumePlacement(t), report)
}

// reportDiskOf reports for the placement as the cluster saw it.
func (f *volumeFixture) reportDiskOf(t *testing.T, placement genDb.Placement, report *agentv1.PlacementStatus) {
	t.Helper()
	report.PlacementId, report.DeploymentId = placement.ID.String(), placement.DeploymentID.String()
	report.ObservedRevision, report.DesiredReplicas = placement.DesiredRevision, 1
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, report)
}

// wantVolumeStatus checks the status of the volume and what its region says, on its page and in the list.
func (f *volumeFixture) wantVolumeStatus(t *testing.T, want resourcev1.ResourceStatus, detail string) {
	t.Helper()
	got, err := f.resources.GetResource(f.as(t, genDb.ScopeRead), &resourcev1.GetResourceRequest{
		Key: &resourcev1.GetResourceRequest_ResourceId{ResourceId: f.volumeID.String()},
	})
	if err != nil {
		t.Fatal(err)
	}
	listed, err := f.resources.ListWorkspaceResources(
		f.as(t, genDb.ScopeRead),
		&resourcev1.ListWorkspaceResourcesRequest{
			WorkspaceId: f.workspaceID(t).String(), EnvironmentId: f.envID.String(),
			Status: want, IncludeFacets: true,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	inList := slices.IndexFunc(listed.GetResources(), func(r *resourcev1.Resource) bool {
		return r.GetId() == f.volumeID.String()
	})
	if inList < 0 {
		t.Fatalf("the list filtered by %v leaves the volume out", want)
	}
	counted := slices.ContainsFunc(listed.GetFacets().GetStatuses(), func(c *resourcev1.ResourceStatusCount) bool {
		return c.GetStatus() == want
	})
	if !counted {
		t.Errorf("the counts %v leave out %v", listed.GetFacets().GetStatuses(), want)
	}
	for place, resource := range map[string]*resourcev1.Resource{
		"on its page": got.GetResource(), "in the list": listed.GetResources()[inList],
	} {
		status := resource.GetEnvironmentStatuses()[0]
		region := status.GetRegions()[0]
		if status.GetStatus() != want || region.GetStatus() != want || region.GetDetail() != detail ||
			(region.GetMessage() != "") != (detail != "") {
			t.Errorf("%s: volume is %v, its region %v: %q %q, want %v and %q",
				place, status.GetStatus(), region.GetStatus(), region.GetMessage(), region.GetDetail(), want, detail)
		}
	}
}

func TestConcurrentVolumesCountEachOtherAgainstTheLimit(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.exec(t, `INSERT INTO org_limit_overrides (org_id, volume_storage_gib, reason)
SELECT org_id, $2, 'test' FROM workspaces WHERE id = $1`, f.workspaceID(t), testVolumeSize+5)

	var group sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		// A workspace's own creates queue on its environments, so each one is in a workspace of its own.
		workspaceID := f.tenant.workspace(t, "racer-"+string(rune('a'+i)))
		ctx, environmentID := f.tenant.owner(t), f.tenant.defaultEnvironment(t, workspaceID)
		group.Go(func() { _, errs[i] = f.createVolumeIn(ctx, workspaceID, environmentID, "racer", 5) })
	}
	group.Wait()
	created := 0
	for _, err := range errs {
		if err == nil {
			created++
			continue
		}
		wantDetail(t, err, connect.CodeResourceExhausted, "15 GiB")
	}
	if created != 1 {
		t.Errorf("%d volumes created, want the one that fits", created)
	}
	wantCode(t, f.grow(t, testVolumeSize+1, f.environment(t).GetRevision()), connect.CodeResourceExhausted)
}

func TestDeletedVolumeCanBeRestoredUntilItsDiskIsDeleted(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	sweeper := NewVolumeSweeper(f.pool, nil)
	restore := func() error {
		_, err := f.resources.RestoreVolume(f.as(t, genDb.ScopeWrite), &resourcev1.RestoreVolumeRequest{
			ResourceId: f.volumeID.String(), EnvironmentId: f.envID.String(),
		})
		return err
	}
	wantCode(t, restore(), connect.CodeFailedPrecondition)
	_, err := f.deleteVolume(t, "wrong", false)
	wantDetail(t, err, connect.CodeInvalidArgument, testVolumeSlug)
	_, err = f.deleteVolume(t, testVolumeSlug, true)
	wantCode(t, err, connect.CodeFailedPrecondition)

	deleteAfter, err := f.deleteVolume(t, testVolumeSlug, false)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if kept := time.Until(*deleteAfter); kept < volumeRetention-time.Minute || kept > volumeRetention {
		t.Errorf("disk kept for %s, want %s", kept, volumeRetention)
	}
	revision := f.environmentRevision(t)
	again, err := f.deleteVolume(t, testVolumeSlug, false)
	if err != nil || again.Sub(*deleteAfter).Abs() > time.Millisecond {
		t.Errorf("second delete = %v, %v, want the first one's time %v", again, err, deleteAfter)
	}
	if f.environmentRevision(t) != revision {
		t.Error("a delete that changed nothing moved the environment's revision")
	}
	if shown := f.environment(t).GetVolume().GetDeleteAfter(); shown == nil {
		t.Error("the volume shows no deletion time")
	}
	wantCode(t, f.grow(t, 20, f.environment(t).GetRevision()), connect.CodeFailedPrecondition)
	if err = sweeper.Run(t.Context()); err != nil || !f.resourceExists(t) {
		t.Fatalf("sweep deleted a volume in its retention (%v)", err)
	}
	if err = restore(); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if shown := f.environment(t).GetVolume().GetDeleteAfter(); shown != nil {
		t.Errorf("restored volume still shows deletion at %v", shown.AsTime())
	}

	if _, err = f.deleteVolume(t, testVolumeSlug, false); err != nil {
		t.Fatal(err)
	}
	f.exec(
		t,
		"UPDATE resource_environments SET volume_delete_after = now() - interval '1 second' WHERE resource_id = $1",
		f.volumeID,
	)
	if err = sweeper.Run(t.Context()); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if f.resourceExists(t) {
		t.Error("the volume outlived its retention")
	}
	if f.livePlacements(t, f.envID) != 1 {
		t.Error("the volume's placement is not marked deleted, or the bucket's is")
	}
	var principal genDb.PrincipalType
	if err = f.pool.QueryRow(t.Context(),
		"SELECT principal_type FROM audit_log WHERE action = $1", audit.VolumeDeleted).Scan(&principal); err != nil {
		t.Fatal(err)
	}
	if principal != genDb.PrincipalTypeSystem {
		t.Errorf("the deletion is recorded as %s, want system", principal)
	}
}

func TestVolumeInItsRetentionCanBeDeletedAtOnce(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	if _, err := f.deleteVolume(t, testVolumeSlug, false); err != nil {
		t.Fatal(err)
	}
	if deleteAfter, err := f.deleteVolume(t, testVolumeSlug, true); err != nil || deleteAfter != nil {
		t.Fatalf("delete at once = %v, %v", deleteAfter, err)
	}
	if f.resourceExists(t) {
		t.Error("the volume remains")
	}
	if n := f.environmentDeploymentCount(t, f.envID); n != 1 {
		t.Errorf("%d deployments in the environment, want the bucket's alone", n)
	}
}

func TestVolumeInUseCannotBeDeleted(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.attach(t)
	_, err := f.deleteVolume(t, testVolumeSlug, false)
	wantDetail(t, err, connect.CodeFailedPrecondition, "svc uses "+testVolumeSlug)

	page, err := f.resources.ListWorkspaceResources(f.as(t, genDb.ScopeRead), &resourcev1.ListWorkspaceResourcesRequest{
		WorkspaceId: f.workspaceID(t).String(),
		Type:        resourcev1.ResourceType_RESOURCE_TYPE_VOLUME,
	})
	if err != nil || len(page.GetResources()) != 1 {
		t.Fatalf("list volumes = %v, %v", page, err)
	}
	user := page.GetResources()[0].GetEnvironments()[0].GetVolume().GetUsedBy()
	if user.GetResourceId() != f.resourceID.String() || user.GetResourceSlug() != planSvc ||
		user.GetResourceType() != resourcev1.ResourceType_RESOURCE_TYPE_SERVICE {
		t.Errorf("list shows user %v, want the service", user)
	}
}

func TestDeleteResourceLeavesVolumesToDeleteVolume(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	_, err := f.resources.DeleteResource(f.as(t, genDb.ScopeAdmin), &resourcev1.DeleteResourceRequest{
		ResourceId: f.volumeID.String(),
	})
	wantCode(t, err, connect.CodeFailedPrecondition)
}

func TestVolumesKeepWhatHoldsThemFromBeingDeleted(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	if _, err := f.deleteVolume(t, testVolumeSlug, false); err != nil {
		t.Fatal(err)
	}
	owner := f.tenant.owner(t)
	var orgID uuid.UUID
	if err := f.pool.QueryRow(
		t.Context(), "SELECT org_id FROM workspaces WHERE id = $1", f.workspaceID(t),
	).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	held := testVolumeSlug + " in " + statusProduction
	_, err := NewEnvironmentServer(f.pool, f.queries, testKeys("k1"), limits.Defaults(), nil, nil).DeleteEnvironment(
		owner, &environmentv1.DeleteEnvironmentRequest{EnvironmentId: f.envID.String()},
	)
	wantDetail(t, err, connect.CodeFailedPrecondition, held)
	_, err = NewWorkspaceServer(f.pool, f.queries, limits.Defaults(), nil).DeleteWorkspace(
		owner, &workspacev1.DeleteWorkspaceRequest{WorkspaceId: f.workspaceID(t).String(), ConfirmDeleteApps: true},
	)
	wantDetail(t, err, connect.CodeFailedPrecondition, held)
	_, err = NewOrgServer(f.pool, f.queries, InvitationConfig{}, limits.Defaults(), nil).DeleteOrg(
		owner, &orgv1.DeleteOrgRequest{OrgId: orgID.String()},
	)
	wantDetail(t, err, connect.CodeFailedPrecondition, held)
}

func TestPreviewVolumesGoAtOnce(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	preview := f.addPreview(t, f.envID, "pr-7", time.Now().Add(time.Hour))
	id, err := f.createVolume(t, "scratch", 1, preview)
	if err != nil {
		t.Fatal(err)
	}
	deleted, err := f.resources.DeleteVolume(f.as(t, genDb.ScopeAdmin), &resourcev1.DeleteVolumeRequest{
		ResourceId: id.String(), EnvironmentId: preview.String(), ConfirmSlug: "scratch",
	})
	if err != nil || deleted.GetDeleteAfter() != nil {
		t.Fatalf("delete a preview's volume = %v, %v, want it gone at once", deleted, err)
	}

	id, err = f.createVolume(t, "attached", 1, preview)
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO resource_environments (resource_id, environment_id, workspace_id, spec, spec_version)
SELECT resource_id, $2, workspace_id, spec, spec_version FROM resource_environments WHERE resource_id = $1`,
		f.resourceID, preview)
	if _, err = f.queries.AttachVolume(t.Context(), genDb.AttachVolumeParams{
		ResourceID: f.resourceID, EnvironmentID: preview, VolumeID: id,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = NewEnvironmentServer(f.pool, f.queries, testKeys("k1"), limits.Defaults(), nil, nil).DeleteEnvironment(
		f.tenant.owner(t), &environmentv1.DeleteEnvironmentRequest{EnvironmentId: preview.String()},
	); err != nil {
		t.Fatalf("delete a preview whose service uses a volume: %v", err)
	}
	if n := f.livePlacements(t, preview); n != 0 {
		t.Errorf("%d placements of the preview are not marked deleted", n)
	}
}

func TestSuspensionStopsTheServiceAndKeepsItsVolume(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatal(err)
	}
	f.mustSuspend(t)

	revisions, err := f.queries.ListClusterPlacementRevisions(t.Context(), f.clusterID)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]uuid.UUID, 0, len(revisions))
	for _, revision := range revisions {
		ids = append(ids, revision.ID)
	}
	listed, err := listSyncPlacements(t.Context(), f.queries, f.clusterID, ids)
	if err != nil {
		t.Fatal(err)
	}
	deleted := map[uuid.UUID]bool{}
	for _, placement := range listed {
		deleted[placement.ResourceID] = placement.DesiredDeleted
	}
	if stopped, sent := deleted[f.resourceID]; !sent || !stopped {
		t.Errorf("service placement sent = %t, deleted = %t, want it deleted", sent, stopped)
	}
	if gone, sent := deleted[f.volumeID]; !sent || gone {
		t.Errorf("volume placement sent = %t, deleted = %t, want it kept", sent, gone)
	}
}

func (f *volumeFixture) environmentRevision(t *testing.T) int64 {
	t.Helper()
	env, err := f.queries.GetEnvironmentByID(t.Context(), f.envID)
	if err != nil {
		t.Fatal(err)
	}
	return env.Revision
}

func TestApplyLeavesVolumesTheFileDoesNotName(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.prepareApply(t)
	if _, err := plan(t, f.deployFixture, applyBucketFile, f.workspaceReadScopes(t)); err != nil {
		t.Fatalf("plan beside a volume: %v", err)
	}
	if _, err := applyFile(
		t, f.deployFixture, applyBucketFile, applyOptions{confirmDestructive: true}, f.applyScopes(t),
	); err != nil {
		t.Fatalf("apply beside a volume: %v", err)
	}
	if state := f.environment(t).GetVolume(); state.GetDeleteAfter() != nil {
		t.Errorf("apply deleted the volume: %v", state)
	}
}

func TestVolumeSizeIsSavedAlone(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	_, err := f.resources.UpdateResource(f.as(t, genDb.ScopeWrite), &resourcev1.UpdateResourceRequest{
		ResourceId: f.volumeID.String(), EnvironmentId: f.envID.String(), VolumeSizeGib: new(int32(20)),
		Revision: f.environment(t).GetRevision(), BucketExpiryRules: &resourcev1.BucketExpiryRules{},
	})
	wantCode(t, err, connect.CodeInvalidArgument)
}

func TestVolumeSweeperPassesVolumesItCannotDelete(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	// Volumes with unreadable settings fail. More of them than one batch are due first.
	f.exec(t, `WITH broken AS (
    INSERT INTO resources (workspace_id, name, slug, description, type, created_by)
    SELECT workspace_id, 'broken-' || n, 'broken-' || n, '', 'volume', created_by
    FROM resources, generate_series(1, $2::int) n WHERE id = $1 RETURNING id, workspace_id
)
INSERT INTO resource_environments (resource_id, environment_id, workspace_id, spec, spec_version, volume_delete_after)
SELECT id, $3, workspace_id, '{"sizeGib": "not a number"}', 1, now() - interval '1 day' FROM broken`,
		f.volumeID, volumeSweepBatch+1, f.envID)
	f.exec(
		t,
		"UPDATE resource_environments SET volume_delete_after = now() - interval '1 second' WHERE resource_id = $1",
		f.volumeID,
	)
	if err := NewVolumeSweeper(f.pool, nil).Run(t.Context()); err == nil {
		t.Error("the sweep reported no error for the volumes it could not delete")
	}
	if f.resourceExists(t) {
		t.Error("volumes that fail kept a later due volume")
	}
}

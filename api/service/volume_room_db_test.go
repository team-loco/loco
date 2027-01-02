package service

import (
	"fmt"
	"sync"
	"testing"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/pkg/configplan"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
)

const (
	testGiB      = int64(1 << 30)
	testPoolName = "data/data_thinpool"
)

// reportPools sends a heartbeat with the pools and the size of the volumes that have a disk.
func (f *deployFixture) reportPools(t *testing.T, pools *agentv1.VolumePools, unread bool) {
	t.Helper()
	heartbeat := healthyHeartbeat()
	heartbeat.Volumes, heartbeat.VolumePools, heartbeat.VolumeRoomUnread = true, pools, unread
	f.agentServer().recordCurrentHeartbeat(t.Context(), f.clusterID, heartbeat)
}

// reportServers reports a pool with the room in GiB for each server, and the GiB of the volumes that have a disk.
func (f *deployFixture) reportServers(t *testing.T, placedGiB int64, roomsGiB ...int64) {
	t.Helper()
	pools := &agentv1.VolumePools{PlacedBytes: placedGiB * testGiB}
	for i, room := range roomsGiB {
		pools.Pools = append(pools.Pools, &clusterv1.VolumePool{
			Server: "server-" + string(rune('a'+i)), Name: testPoolName,
			SizeBytes: 1000 * testGiB, PromisedBytes: (1000 - room) * testGiB, RoomBytes: room * testGiB,
		})
	}
	f.reportPools(t, pools, false)
}

// adminCluster is the fixture's cluster as an operator reads it.
func (f *deployFixture) adminCluster(t *testing.T) *clusterv1.Cluster {
	t.Helper()
	cfg := testAgentConfig()
	server := NewClusterAdminServer(
		f.pool, f.queries, cfg.JoinTokenTTL, cfg.JoinTokenMaxTTL, testHeartbeatInterval, nil,
	)
	listed, err := server.ListClusters(systemAdminContext(t), &clusterv1.ListClustersRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, cluster := range listed.GetClusters() {
		if cluster.GetId() == f.clusterID.String() {
			return cluster
		}
	}
	t.Fatal("the cluster is not listed")
	return nil
}

func TestOperatorsSeeStorageWithoutAnyPool(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.reportPools(t, &agentv1.VolumePools{}, false)
	if cluster := f.adminCluster(t); !cluster.GetVolumesSharePools() || len(cluster.GetVolumePools()) != 0 {
		t.Errorf("shares pools = %t, pools = %v; want true and none",
			cluster.GetVolumesSharePools(), cluster.GetVolumePools())
	}
	f.wantRoom(t, 0)
}

func TestOperatorsSeeWhatEachServerHasPromised(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	pool := &clusterv1.VolumePool{
		Server: "dell-2", Name: testPoolName, SizeBytes: 100, PromisedBytes: 60, UsedBytes: 20, RoomBytes: 25,
		ReserveBytes: 15,
	}
	empty := &clusterv1.VolumePool{Server: "dell-3", Name: testPoolName}
	want := []*clusterv1.VolumePool{pool, empty}
	matches := func(got []*clusterv1.VolumePool) bool {
		return len(got) == 2 && proto.Equal(got[0], want[0]) && proto.Equal(got[1], want[1])
	}

	f.reportPools(t, &agentv1.VolumePools{Pools: want, PlacedBytes: 60}, false)
	if got := f.adminCluster(t).GetVolumePools(); !matches(got) {
		t.Fatalf("pools = %v, want %v", got, want)
	}
	f.reportPools(t, nil, true)
	if got := f.adminCluster(t).GetVolumePools(); !matches(got) {
		t.Errorf("pools after a failed read = %v, want the last ones", got)
	}
	f.reportPools(t, nil, false)
	if got := f.adminCluster(t); got.GetVolumesSharePools() || len(got.GetVolumePools()) != 0 {
		t.Errorf("shares pools = %t, pools = %v; want neither for a class that reserves the full size",
			got.GetVolumesSharePools(), got.GetVolumePools())
	}
}

// wantRoom checks that a new volume and growth of the fixture's one are refused past the room in GiB, and that the
// region says so.
func (f *volumeFixture) wantRoom(t *testing.T, roomGiB int32) {
	t.Helper()
	detail := fmt.Sprintf("%s has room for %d GiB more, and this needs %d GiB", testRegion, roomGiB, roomGiB+1)
	_, err := f.createVolume(t, "too-large", roomGiB+1, f.envID)
	wantDetail(t, err, connect.CodeFailedPrecondition, detail)
	environment := f.environment(t)
	err = f.grow(t, environment.GetSpec().GetVolume().GetSizeGib()+roomGiB+1, environment.GetRevision())
	wantDetail(t, err, connect.CodeFailedPrecondition, detail)
	for _, region := range listRegions(t, f.resources, f.workspaceReadScopes(t), f.envID.String()) {
		if region.GetRegion() == testRegion && region.GetVolumeLargestFreeBytes() != int64(roomGiB)*testGiB {
			t.Errorf("the region says %d bytes fit, want %d GiB", region.GetVolumeLargestFreeBytes(), roomGiB)
		}
	}
}

func TestVolumesWithoutADiskTakeRoom(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)

	// The fixture's volume of 10 GiB waits for its disk.
	f.reportServers(t, 0, 30, 20)
	f.wantRoom(t, 30)
	if _, err := f.createVolume(t, "first", 30, f.envID); err != nil {
		t.Fatalf("create a volume of the roomiest server's size: %v", err)
	}
	f.wantRoom(t, 10)
	if err := f.grow(t, testVolumeSize+4, f.environment(t).GetRevision()); err != nil {
		t.Fatalf("grow: %v", err)
	}
	f.wantRoom(t, 6)

	// The cluster made both disks, one before its volume grew.
	f.reportServers(t, 40, 0, 10)
	f.wantRoom(t, 6)
	f.reportServers(t, 44, 0, 6)
	f.wantRoom(t, 6)
}

func TestSpaceThatNoVolumeWasPromisedCountsOnce(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	// The fixture's volume of 10 GiB waits for its disk while a restore fills a temporary one.
	f.reportPools(t, &agentv1.VolumePools{Pools: []*clusterv1.VolumePool{{
		Server: "server-a", Name: testPoolName, SizeBytes: 100 * testGiB, PromisedBytes: 60 * testGiB,
		UsedBytes: 75 * testGiB, RoomBytes: 25 * testGiB,
	}}}, false)
	f.wantRoom(t, 25)
}

func TestDeletedAndLostDisksInTheRoomForVolumes(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.reportServers(t, 0, 40)
	f.wantRoom(t, 30)

	// The cluster still has the disk until it confirms the deletion.
	const update = "UPDATE placements SET volume_disk_since = now(), volume_size_gib = $2, desired_deleted = $3, " +
		"desired_spec = CASE WHEN NOT $3 THEN desired_spec END WHERE resource_id = $1"
	f.exec(t, update, f.volumeID, nil, false)
	if _, err := f.createVolume(t, "beside-a-lost-disk", 40, f.envID); err != nil {
		t.Errorf("a lost disk takes room: %v", err)
	}
	f.exec(t, update, f.volumeID, testVolumeSize, true)
	f.reportServers(t, 40, 15)
	_, err := f.createVolume(t, "beside-a-deleted-disk", 6, f.envID)
	wantDetail(t, err, connect.CodeFailedPrecondition, "5 GiB more")
}

func TestARestoredVolumeNeedsRoom(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.exec(t, "UPDATE clusters SET volume_backups = true")
	f.reportDisk(t, &agentv1.PlacementStatus{VolumeBackups: testBackups()})
	f.reportServers(t, testVolumeSize, 9)
	_, err := f.restore(t, nil)
	wantDetail(t, err, connect.CodeFailedPrecondition, "9 GiB more")
	f.reportServers(t, testVolumeSize, 15)
	if _, err = f.restore(t, nil); err != nil {
		t.Fatalf("restore: %v", err)
	}
	f.wantRoom(t, 5)
}

func TestConcurrentVolumesCountEachOtherAgainstTheRoom(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.reportServers(t, 0, testVolumeSize+5)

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
		wantDetail(t, err, connect.CodeFailedPrecondition, "0 GiB more")
	}
	if created != 1 {
		t.Errorf("%d volumes created, want the one that fits", created)
	}
}

func TestAPlanCountsVolumesWithoutADisk(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	f.reportServers(t, 0, 20)
	f.apply(t, volumeFile(15))
	f.wantPlanError(t, volumeFile(21), testVolumeSlug, configplan.ErrVolumeNoRoom, "5 GiB more")
	f.apply(t, volumeFile(20))
	if _, err := f.createVolume(t, "other", 1, f.envID); err == nil {
		t.Error("created a volume in a region whose room is promised")
	}
	f.wantNoChanges(t, volumeFile(20))
}

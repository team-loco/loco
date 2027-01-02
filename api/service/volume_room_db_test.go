package service

import (
	"testing"

	"google.golang.org/protobuf/proto"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
)

// reportPools sends a heartbeat with the pools and the size of the volumes that have a disk.
func (f *deployFixture) reportPools(t *testing.T, pools *agentv1.VolumePools, unread bool) {
	t.Helper()
	heartbeat := healthyHeartbeat()
	heartbeat.Volumes, heartbeat.VolumePools, heartbeat.VolumeRoomUnread = true, pools, unread
	f.agentServer().recordCurrentHeartbeat(t.Context(), f.clusterID, heartbeat)
}

// adminPools are the pools an operator reads for the fixture's cluster.
func (f *deployFixture) adminPools(t *testing.T) []*clusterv1.VolumePool {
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
			return cluster.GetVolumePools()
		}
	}
	t.Fatal("the cluster is not listed")
	return nil
}

func TestOperatorsSeeWhatEachServerHasPromised(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	pool := &clusterv1.VolumePool{
		Server: "dell-2", Name: "data/data_thinpool", SizeBytes: 100, PromisedBytes: 60, UsedBytes: 20, RoomBytes: 25,
		ReserveBytes: 15,
	}
	empty := &clusterv1.VolumePool{Server: "dell-3", Name: "data/data_thinpool"}
	want := []*clusterv1.VolumePool{pool, empty}
	matches := func(got []*clusterv1.VolumePool) bool {
		return len(got) == 2 && proto.Equal(got[0], want[0]) && proto.Equal(got[1], want[1])
	}

	f.reportPools(t, &agentv1.VolumePools{Pools: want, PlacedBytes: 60}, false)
	if got := f.adminPools(t); !matches(got) {
		t.Fatalf("pools = %v, want %v", got, want)
	}
	f.reportPools(t, nil, true)
	if got := f.adminPools(t); !matches(got) {
		t.Errorf("pools after a failed read = %v, want the last ones", got)
	}
	f.reportPools(t, nil, false)
	if got := f.adminPools(t); len(got) != 0 {
		t.Errorf("pools of a class that reserves the full size = %v, want none", got)
	}
}

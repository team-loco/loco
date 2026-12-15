package service

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	genDb "github.com/team-loco/loco/api/gen/db"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

func TestDeploymentProtoPlacements(t *testing.T) {
	started := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	completed := started.Add(time.Minute)
	previous, replacement, cluster := uuid.New(), uuid.New(), uuid.New()
	live, empty, finished := "region-live", "region-empty", "region-finished"
	row := genDb.GetDeploymentViewRow{
		Deployment: genDb.Deployment{
			ID: uuid.New(), ResourceID: uuid.New(), Spec: []byte(`{}`), Status: genDb.DeploymentStatusRunning,
		},
		ResourceType: genDb.ResourceTypeService,
		RequestedBy:  []byte(`{}`),
	}
	snapshot := []byte(`{"replicas":[{"name":"snapshot"}]}`)
	regions := []genDb.ListDeploymentRegionViewsRow{
		{
			ClusterID: cluster, Region: live, DesiredReplicas: 2, Status: genDb.PlacementStatusRunning,
			Image: "nginx:1.27", StartedAt: &started, Revision: 3, Snapshot: snapshot,
			PreviousDeploymentID: &previous, Live: true,
			Observed: [][]byte{[]byte(`[{"name":"a"},{"name":"b"}]`), []byte(`[]`), []byte(`[{"name":"c"}]`)},
		},
		{
			ClusterID: cluster, Region: empty, Status: genDb.PlacementStatusRunning, Snapshot: snapshot,
			Live: true,
		},
		{
			ClusterID: cluster, Region: finished, Status: genDb.PlacementStatusSuperseded,
			StartedAt: &started, CompletedAt: &completed, SupersededBy: &replacement, Snapshot: snapshot,
		},
	}
	deployment, err := deploymentProto(row, regions)
	if err != nil {
		t.Fatal(err)
	}
	replicas := func(names ...string) []*deploymentv1.Replica {
		list := make([]*deploymentv1.Replica, 0, len(names))
		for _, name := range names {
			list = append(list, &deploymentv1.Replica{Name: name})
		}
		return list
	}
	want := []*deploymentv1.DeploymentPlacement{
		{
			ClusterId: cluster.String(), Region: live, DesiredReplicas: 2,
			Status: deploymentv1.PlacementStatus_PLACEMENT_STATUS_RUNNING, Image: "nginx:1.27",
			StartedAt: timestamppb.New(started), CurrentRevision: 3, PreviousDeploymentId: previous.String(),
			Live: true, Replicas: replicas("a", "b", "c"),
		},
		{
			ClusterId: cluster.String(), Region: empty,
			Status: deploymentv1.PlacementStatus_PLACEMENT_STATUS_RUNNING, Live: true,
		},
		{
			ClusterId: cluster.String(), Region: finished,
			Status:    deploymentv1.PlacementStatus_PLACEMENT_STATUS_SUPERSEDED,
			StartedAt: timestamppb.New(started), CompletedAt: timestamppb.New(completed),
			SupersededBy: replacement.String(), Replicas: replicas("snapshot"),
		},
	}
	got := deployment.GetPlacements()
	if !slices.EqualFunc(got, want, func(a, b *deploymentv1.DeploymentPlacement) bool { return proto.Equal(a, b) }) {
		t.Errorf("placements = %v, want %v", got, want)
	}
}

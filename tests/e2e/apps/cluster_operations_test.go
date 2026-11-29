package apps

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	"github.com/team-loco/loco/tests/e2e/platform"
	corev1 "k8s.io/api/core/v1"
)

func TestClusterCapacityReachesOperators(t *testing.T) {
	t.Parallel()
	var nodes corev1.NodeList
	p.MustGet(t, &nodes, "nodes")
	var cpu, memory int64
	var pods int32
	for _, node := range nodes.Items {
		cpu += node.Status.Allocatable.Cpu().MilliValue()
		memory += node.Status.Allocatable.Memory().Value()
		pods += int32(node.Status.Allocatable.Pods().Value())
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := platform.Poll(ctx, func(ctx context.Context) error {
		response, err := p.Admin.ClusterAdmin.ListClusters(ctx, &clusterv1.ListClustersRequest{})
		if err != nil {
			return err
		}
		for _, cluster := range response.GetClusters() {
			if cluster.GetId() != p.ClusterID {
				continue
			}
			capacity := cluster.GetCapacity()
			if capacity == nil || capacity.GetStale() {
				return fmt.Errorf("capacity sample is not fresh: %v", capacity)
			}
			if capacity.GetCpuMillicoresAllocatable() != cpu || capacity.GetMemoryBytesAllocatable() != memory ||
				capacity.GetPodsAllocatable() != pods {
				return fmt.Errorf(
					"capacity %v differs from real nodes: CPU %d memory %d pods %d",
					capacity,
					cpu,
					memory,
					pods,
				)
			}
			if capacity.GetPodsAssigned() < capacity.GetPodsRunning() || capacity.GetCpuMillicoresRequested() <= 0 ||
				capacity.GetMemoryBytesRequested() <= 0 {
				return fmt.Errorf("capacity reservation sample incomplete: %v", capacity)
			}
			_, err = p.Admin.ClusterAdmin.GetClusterOperations(
				ctx,
				&clusterv1.GetClusterOperationsRequest{ClusterId: cluster.GetId()},
			)
			return err
		}
		return fmt.Errorf("cluster %s is not listed", p.ClusterID)
	}); err != nil {
		t.Fatal(err)
	}
}

// TestTheAgentReportsTheFreeRoomOfEachNode checks the per-node room the API stores from the
// agent's heartbeats against the kind cluster's nodes: every node that takes Loco's pods is
// listed with its platform, and its free room fits within what it can allocate.
func TestTheAgentReportsTheFreeRoomOfEachNode(t *testing.T) {
	t.Parallel()
	var nodes corev1.NodeList
	p.MustGet(t, &nodes, "nodes")
	want := map[string]corev1.Node{}
	for _, node := range nodes.Items {
		if takesLocoPods(node) {
			want[node.Name] = node
		}
	}
	if len(want) == 0 {
		t.Fatal("no kind node takes Loco's pods")
	}
	type room struct {
		Name     string `json:"name"`
		Platform string `json:"platform"`
		CPU      int64  `json:"cpuMillicores"`
		Memory   int64  `json:"memoryBytes"`
		Pods     int64  `json:"pods"`
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := platform.Poll(ctx, func(ctx context.Context) error {
		var stored []byte
		if err := p.DB.QueryRow(ctx, "SELECT capacity_nodes FROM cluster_heartbeats WHERE cluster_id = $1",
			p.ClusterID).Scan(&stored); err != nil {
			return err
		}
		var rooms []room
		if err := json.Unmarshal(stored, &rooms); err != nil {
			return err
		}
		names := make([]string, 0, len(rooms))
		for _, got := range rooms {
			names = append(names, got.Name)
			node, listed := want[got.Name]
			if !listed {
				continue
			}
			allocatable := node.Status.Allocatable
			if got.Platform != "linux/"+node.Status.NodeInfo.Architecture {
				return fmt.Errorf(
					"node %s platform %q, want linux/%s",
					got.Name,
					got.Platform,
					node.Status.NodeInfo.Architecture,
				)
			}
			// The node runs the platform's pods, so some but not all of each resource is free.
			partlyFree := func(free int64, allocatable int64) bool { return free > 0 && free < allocatable }
			cpuFree := partlyFree(got.CPU, allocatable.Cpu().MilliValue())
			memoryFree := partlyFree(got.Memory, allocatable.Memory().Value())
			podsFree := partlyFree(got.Pods, allocatable.Pods().Value())
			if !cpuFree || !memoryFree || !podsFree {
				return fmt.Errorf(
					"node %s free room %+v is not below its allocatable %v with pods running",
					got.Name,
					got,
					allocatable,
				)
			}
		}
		slices.Sort(names)
		if wantNames := slices.Sorted(maps.Keys(want)); !slices.Equal(names, wantNames) {
			return fmt.Errorf("stored nodes %v, want %v", names, wantNames)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// takesLocoPods matches the agent's rule: Loco's pods have no tolerations, so the node must be
// Ready, not cordoned and free of NoSchedule and NoExecute taints.
func takesLocoPods(node corev1.Node) bool {
	if node.Spec.Unschedulable {
		return false
	}
	for _, taint := range node.Spec.Taints {
		if taint.Effect == corev1.TaintEffectNoSchedule || taint.Effect == corev1.TaintEffectNoExecute {
			return false
		}
	}
	for _, condition := range node.Status.Conditions {
		if condition.Type == corev1.NodeReady {
			return condition.Status == corev1.ConditionTrue
		}
	}
	return false
}

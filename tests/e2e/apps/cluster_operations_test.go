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
// listed with its platform, and a pod with a known request outside Loco's namespaces takes
// exactly that much from its node's room. It reserves room on a node the other tests deploy
// to, so it does not run in parallel.
func TestTheAgentReportsTheFreeRoomOfEachNode(t *testing.T) {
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
	before := storedRoom(t)
	names := make([]string, 0, len(before))
	for name, got := range before {
		names = append(names, name)
		if node, listed := want[name]; listed && got.Platform != "linux/"+node.Status.NodeInfo.Architecture {
			t.Fatalf("node %s platform %q, want linux/%s", name, got.Platform, node.Status.NodeInfo.Architecture)
		}
	}
	slices.Sort(names)
	if wantNames := slices.Sorted(maps.Keys(want)); !slices.Equal(names, wantNames) {
		t.Fatalf("stored nodes %v, want %v", names, wantNames)
	}

	const reservationCPU, reservationMemory = 100, 64 << 20
	node := names[0]
	p.MustKubectl(t, "create", "namespace", reservationNamespace)
	p.DeleteOnCleanup(t, "namespace", reservationNamespace)
	p.MustApply(t, fmt.Sprintf(`apiVersion: v1
kind: Pod
metadata: {name: reservation, namespace: %s}
spec:
  nodeName: %s
  terminationGracePeriodSeconds: 0
  containers:
  - name: reservation
    image: %s
    resources: {requests: {cpu: %dm, memory: %d}}
`, reservationNamespace, node, p.PublicImage, reservationCPU, reservationMemory))
	wantRoom := before[node]
	wantRoom.CPU -= reservationCPU
	wantRoom.Memory -= reservationMemory
	wantRoom.Pods--
	waitRoom(t, node, wantRoom, "after the reservation")

	// The next tests deploy to this node, so its room returns before this test ends.
	p.MustKubectl(t, "-n", reservationNamespace, "delete", "pod", "reservation", "--wait=true", "--timeout=60s")
	waitRoom(t, node, before[node], "once the reservation is deleted")
}

func waitRoom(t *testing.T, node string, want nodeRoom, when string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := platform.Poll(ctx, func(context.Context) error {
		if got := storedRoom(t)[node]; got != want {
			return fmt.Errorf("node %s free room %+v, want %+v %s", node, got, want, when)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

const reservationNamespace = "e2e-room-reservation"

// nodeRoom is one node's entry in the capacity report the API stores.
type nodeRoom struct {
	Name     string `json:"name"`
	Platform string `json:"platform"`
	CPU      int64  `json:"cpuMillicores"`
	Memory   int64  `json:"memoryBytes"`
	Pods     int64  `json:"pods"`
}

// storedRoom reads the free room of each node from the cluster's latest stored capacity report.
func storedRoom(t *testing.T) map[string]nodeRoom {
	t.Helper()
	var stored []byte
	if err := p.DB.QueryRow(t.Context(), "SELECT capacity_nodes FROM cluster_heartbeats WHERE cluster_id = $1",
		p.ClusterID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var rooms []nodeRoom
	if err := json.Unmarshal(stored, &rooms); err != nil {
		t.Fatal(err)
	}
	byName := make(map[string]nodeRoom, len(rooms))
	for _, room := range rooms {
		byName[room.Name] = room
	}
	return byName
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

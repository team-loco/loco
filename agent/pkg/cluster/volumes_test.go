package cluster

import (
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/team-loco/loco/k8sapi/volumepool"
)

const (
	testStorageClass = "disks"
	testNodeLabel    = "disks.test.loco.io/node"
	testCordonedNode = "cordoned"

	testReservePercent = 10
)

func segment(name, class, capacity, maximum string) *storagev1.CSIStorageCapacity {
	published := &storagev1.CSIStorageCapacity{
		Name: name, Namespace: "storage",
		StorageClassName: class,
		NodeTopology:     &metav1.LabelSelector{MatchLabels: map[string]string{testNodeLabel: name}},
	}
	if capacity != "" {
		published.Capacity = new(resource.MustParse(capacity))
	}
	if maximum != "" {
		published.MaximumVolumeSize = new(resource.MustParse(maximum))
	}
	return published
}

// volumeInspector knows nodes a and b, and a cordoned one, and the storage pools of the LVM nodes.
func volumeInspector(t *testing.T, client kubernetes.Interface, lvm ...runtime.Object) *Inspector {
	t.Helper()
	inspector := NewInspector(client, "", "")
	inspector.capacity = &capacityWatch{ctx: t.Context(), ready: make(chan struct{}),
		nodes: newCapacityStore(), pods: newCapacityStore()}
	close(inspector.capacity.ready)
	for _, name := range []string{"a", "b", testCordonedNode} {
		n := node(name, "4", "8Gi", "110")
		n.Labels = map[string]string{testNodeLabel: name}
		n.Spec.Unschedulable = name == testCordonedNode
		n.Status.NodeInfo = corev1.NodeSystemInfo{OperatingSystem: testCapacityOS, Architecture: testCapacityAMD}
		n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
		if err := inspector.capacity.nodes.Add(n); err != nil {
			t.Fatal(err)
		}
	}
	kinds := map[schema.GroupVersionResource]string{volumepool.Nodes: "LVMNodeList"}
	nodes := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds, lvm...)
	// Every disk but untrackedDisk is of a volume with a Placement.
	disks, err := client.CoreV1().PersistentVolumes().List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	placements := ctrlfake.NewClientBuilder().WithScheme(placementScheme(t))
	for _, disk := range disks.Items {
		if disk.Name != untrackedDisk {
			placements.WithObjects(volumePlacement(disk.Name))
		}
	}
	cfg := VolumeConfig{
		StorageClass: testStorageClass, ReservePercent: testReservePercent, Placements: placements.Build(),
	}
	if err := inspector.startVolumes(t.Context(), client, nodes, cfg); err != nil {
		t.Fatal(err)
	}
	return inspector
}

func storageClass(name, provisioner string, parameters map[string]string) *storagev1.StorageClass {
	return &storagev1.StorageClass{Name: name, Provisioner: provisioner, Parameters: parameters}
}

func TestVolumeRoomIsTheLargestVolumeThatFitsOnOneNode(t *testing.T) {
	for name, test := range map[string]struct {
		published []runtime.Object
		want      *int64
	}{
		"the roomiest node, not the sum": {
			published: []runtime.Object{
				segment("a", testStorageClass, "3Gi", ""), segment("b", testStorageClass, "5Gi", ""),
			},
			want: new(int64(5 << 30)),
		},
		"a driver's limit on one disk": {
			published: []runtime.Object{segment("a", testStorageClass, "9Gi", "2Gi")},
			want:      new(int64(2 << 30)),
		},
		"full nodes are not unknown": {
			published: []runtime.Object{segment("a", testStorageClass, "0", "")},
			want:      new(int64(0)),
		},
		"a node that takes no new work has no room to offer": {
			published: []runtime.Object{
				segment("a", testStorageClass, "3Gi", ""), segment(testCordonedNode, testStorageClass, "9Gi", ""),
			},
			want: new(int64(3 << 30)),
		},
		"only nodes that take no new work are not unknown": {
			published: []runtime.Object{segment(testCordonedNode, testStorageClass, "9Gi", "")},
			want:      new(int64(0)),
		},
		"another class's space does not count": {
			published: []runtime.Object{segment("a", "other", "9Gi", "")},
		},
		"a node that has not reported yet": {
			published: []runtime.Object{segment("a", testStorageClass, "", "")},
		},
	} {
		t.Run(name, func(t *testing.T) {
			class := storageClass(testStorageClass, "disks.test.loco.io", nil)
			inspector := volumeInspector(t, fake.NewClientset(append(test.published, class)...))
			room, err := inspector.VolumeRoom(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if room.Pools != nil {
				t.Errorf("pools = %v, want none", room.Pools)
			}
			got := room.LargestFreeBytes
			if (got == nil) != (test.want == nil) || got != nil && *got != *test.want {
				t.Errorf("room = %v, want %v", got, test.want)
			}
		})
	}
}

func TestVolumeRoomReportsAFailedRead(t *testing.T) {
	refused := errors.New("refused")
	client := fake.NewClientset(storageClass(testStorageClass, "disks.test.loco.io", nil))
	client.PrependReactor("list", "csistoragecapacities",
		func(ktesting.Action) (bool, runtime.Object, error) { return true, nil, refused })
	if _, err := volumeInspector(t, client).VolumeRoom(t.Context()); !errors.Is(err, refused) {
		t.Errorf("error = %v, want %v", err, refused)
	}
}

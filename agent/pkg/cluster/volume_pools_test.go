package cluster

import (
	"maps"
	"testing"

	"google.golang.org/protobuf/proto"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	"github.com/team-loco/loco/k8sapi/volumepool"
)

const (
	gib           = int64(1 << 30)
	testGroup     = "data"
	testPool      = "data/data_thinpool"
	testWorkspace = "loco-ws-1"
	lvmServerKey  = "openebs.io/nodename"
	lvmGroupKey   = "openebs.io/volgroup"
	keyName       = "name"
	keySize       = "size"
)

// thinPool is one pool as the driver writes it in an LVMNode.
func thinPool(name, size, unused string) any {
	return map[string]any{keyName: name, keySize: size, "free": unused}
}

// untrackedDisk is the disk of a volume whose Placement is gone.
const untrackedDisk = "untracked"

func placementScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := locoControllerV1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func volumePlacement(volumeID string) *locoControllerV1.Placement {
	return &locoControllerV1.Placement{
		Name: locoControllerV1.PlacementName(volumeID), Namespace: testWorkspace,
		Spec: locoControllerV1.PlacementSpec{Type: locoControllerV1.ResourceTypeVolume},
	}
}

func lvmServerWith(name, group string, pools ...any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "local.openebs.io/v1alpha1", "kind": "LVMNode",
		"metadata": map[string]any{keyName: name, "namespace": "openebs"},
		"volumeGroups": []any{
			map[string]any{keyName: group, keySize: "180552Mi", "thinPools": pools},
			map[string]any{keyName: "system", keySize: "50Gi"},
		},
	}}
}

func thinStorageClass(extra map[string]string) *storagev1.StorageClass {
	parameters := map[string]string{"storage": "lvm", "volgroup": testGroup, "thinProvision": "yes"}
	maps.Copy(parameters, extra)
	return storageClass(testStorageClass, volumepool.Driver, parameters)
}

// disk is a volume's disk of the thin class on server a.
func disk(name, size string, change func(*corev1.PersistentVolume)) *corev1.PersistentVolume {
	made := &corev1.PersistentVolume{
		Name: name,
		Spec: corev1.PersistentVolumeSpec{
			StorageClassName: testStorageClass,
			Capacity:         corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)},
			ClaimRef: &corev1.ObjectReference{
				Namespace: testWorkspace, Name: locoControllerV1.VolumeClaimName(name),
			},
			NodeAffinity: &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{{
					Key: lvmServerKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"a"},
				}}}},
			}},
			CSI: &corev1.CSIPersistentVolumeSource{
				Driver: volumepool.Driver, VolumeAttributes: map[string]string{lvmGroupKey: testGroup},
			},
		},
		Status: corev1.PersistentVolumeStatus{Phase: corev1.VolumeBound},
	}
	if change != nil {
		change(made)
	}
	return made
}

func TestVolumeRoomOfAThinClassCountsWhatEachServerPromised(t *testing.T) {
	type test struct {
		class   *storagev1.StorageClass
		objects []runtime.Object
		servers []runtime.Object
		largest int64
		placed  int64
		pools   []*clusterv1.VolumePool
	}
	for name, test := range map[string]test{
		"the full size of a volume counts, whatever it holds": {
			objects: []runtime.Object{disk("1", "30Gi", nil), disk("2", "20Gi", nil)},
			servers: []runtime.Object{lvmServerWith("a", testGroup, thinPool("data_thinpool", "100Gi", "99Gi"))},
			largest: 40 * gib, placed: 50 * gib,
			pools: []*clusterv1.VolumePool{{
				Server: "a", Name: testPool, SizeBytes: 100 * gib, ReserveBytes: 10 * gib,
				PromisedBytes: 50 * gib, UsedBytes: gib, RoomBytes: 40 * gib,
			}},
		},
		"the free space counts when it is less than what is not promised": {
			servers: []runtime.Object{lvmServerWith("a", testGroup, thinPool("data_thinpool", "100Gi", "3Gi"))},
			largest: 3 * gib,
			pools: []*clusterv1.VolumePool{{
				Server: "a", Name: testPool, SizeBytes: 100 * gib, ReserveBytes: 10 * gib,
				UsedBytes: 97 * gib, RoomBytes: 3 * gib,
			}},
		},
		"a pool that promised more than it has takes nothing": {
			objects: []runtime.Object{disk("1", "150Gi", nil)},
			servers: []runtime.Object{lvmServerWith("a", testGroup, thinPool("data_thinpool", "100Gi", "100Gi"))},
			placed:  150 * gib,
			pools: []*clusterv1.VolumePool{{
				Server: "a", Name: testPool, SizeBytes: 100 * gib, ReserveBytes: 10 * gib, PromisedBytes: 150 * gib,
			}},
		},
		"the roomiest open server, and a cordoned one has no room": {
			objects: []runtime.Object{disk("1", "80Gi", nil)},
			servers: []runtime.Object{
				lvmServerWith("a", testGroup, thinPool("data_thinpool", "100Gi", "100Gi")),
				lvmServerWith("b", testGroup, thinPool("data_thinpool", "50Gi", "50Gi")),
				lvmServerWith(testCordonedNode, testGroup, thinPool("data_thinpool", "200Gi", "200Gi")),
			},
			largest: 45 * gib, placed: 80 * gib,
			pools: []*clusterv1.VolumePool{
				{
					Server: "a", Name: testPool, SizeBytes: 100 * gib, ReserveBytes: 10 * gib,
					PromisedBytes: 80 * gib, RoomBytes: 10 * gib,
				},
				{Server: "b", Name: testPool, SizeBytes: 50 * gib, ReserveBytes: 5 * gib, RoomBytes: 45 * gib},
				{Server: testCordonedNode, Name: testPool, SizeBytes: 200 * gib, ReserveBytes: 20 * gib},
			},
		},
		"a server without its pool is listed with no size": {
			servers: []runtime.Object{
				lvmServerWith("a", testGroup),
				lvmServerWith("b", "other", thinPool("data_thinpool", "50Gi", "50Gi")),
			},
			pools: []*clusterv1.VolumePool{{Server: "a", Name: testPool}},
		},
		"only the disks that share the pool are promised from it": {
			objects: []runtime.Object{
				storageClass("full", volumepool.Driver, map[string]string{"volgroup": testGroup}),
				disk("1", "1Gi", nil),
				disk("full-size", "2Gi", func(pv *corev1.PersistentVolume) { pv.Spec.StorageClassName = "full" }),
				disk("deleted-class", "4Gi", func(pv *corev1.PersistentVolume) { pv.Spec.StorageClassName = "gone" }),
				disk("copy", "8Gi", func(pv *corev1.PersistentVolume) {
					pv.Spec.ClaimRef.Namespace = locoControllerV1.VolumeCopyNamespace
				}),
				disk("other-software", "16Gi", func(pv *corev1.PersistentVolume) { pv.Spec.ClaimRef.Name = "db" }),
				disk("volume-named-claim-elsewhere", "3Gi", func(pv *corev1.PersistentVolume) {
					pv.Spec.ClaimRef.Namespace = "other-app"
				}),
				disk("released", "32Gi", func(pv *corev1.PersistentVolume) {
					pv.Status.Phase = corev1.VolumeReleased
				}),
				disk(untrackedDisk, "5Gi", nil),
			},
			servers: []runtime.Object{lvmServerWith("a", testGroup, thinPool("data_thinpool", "100Gi", "100Gi"))},
			largest: 29 * gib, placed: 7 * gib,
			pools: []*clusterv1.VolumePool{{
				Server: "a", Name: testPool, SizeBytes: 100 * gib, ReserveBytes: 10 * gib,
				PromisedBytes: 61 * gib, RoomBytes: 29 * gib,
			}},
		},
		"no server has a volume group of the class": {
			servers: []runtime.Object{lvmServerWith("a", "other", thinPool("data_thinpool", "50Gi", "50Gi"))},
		},
		"the driver's own pool counts for a class that names another": {
			class: storageClass(testStorageClass, volumepool.Driver, map[string]string{
				"vgpattern": "^da.*", "thinProvision": "yes", "thinPoolName": "fast",
			}),
			objects: []runtime.Object{
				disk("1", "10Gi", nil),
				disk("deleted-class", "4Gi", func(pv *corev1.PersistentVolume) { pv.Spec.StorageClassName = "gone" }),
			},
			servers: []runtime.Object{lvmServerWith("a", testGroup,
				thinPool("data_thinpool", "100Gi", "100Gi"), thinPool("fast", "50Gi", "50Gi"))},
			largest: 76 * gib, placed: 14 * gib,
			pools: []*clusterv1.VolumePool{{
				Server: "a", Name: testPool, SizeBytes: 100 * gib, ReserveBytes: 10 * gib,
				PromisedBytes: 14 * gib, RoomBytes: 76 * gib,
			}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			class := test.class
			if class == nil {
				class = thinStorageClass(nil)
			}
			client := fake.NewClientset(append(test.objects, class)...)
			room, err := volumeInspector(t, client, test.servers...).VolumeRoom(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if room.LargestFreeBytes == nil || *room.LargestFreeBytes != test.largest {
				t.Errorf("largest = %v, want %d", room.LargestFreeBytes, test.largest)
			}
			want := &agentv1.VolumePools{Pools: test.pools, PlacedBytes: test.placed}
			if !proto.Equal(want, room.Pools) {
				t.Errorf("pools = %v\nwant %v", room.Pools, want)
			}
		})
	}
}

func TestVolumeRoomLeavesOutServersTheClassDoesNotUse(t *testing.T) {
	class := thinStorageClass(nil)
	class.AllowedTopologies = []corev1.TopologySelectorTerm{{
		MatchLabelExpressions: []corev1.TopologySelectorLabelRequirement{{Key: testNodeLabel, Values: []string{"b"}}},
	}}
	room, err := volumeInspector(t, fake.NewClientset(class),
		lvmServerWith("a", testGroup, thinPool("data_thinpool", "100Gi", "100Gi")),
		lvmServerWith("b", testGroup, thinPool("data_thinpool", "10Gi", "10Gi")),
	).VolumeRoom(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := *room.LargestFreeBytes; got != 9*gib {
		t.Errorf("largest = %d, want %d", got, 9*gib)
	}
}

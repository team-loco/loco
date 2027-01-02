package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/team-loco/loco/agent/pkg/cluster"
)

const (
	testStorageClass    = "disks"
	testVolumeFreeBytes = int64(5 << 30)
	testVolumeNode      = "node"
)

// testVolumeRoom is a storage class and what its driver publishes for testVolumeNode with testVolumeFreeBytes free.
func testVolumeRoom() []runtime.Object {
	class := &storagev1.StorageClass{Name: testStorageClass, Provisioner: "disks.test.loco.io"}
	return []runtime.Object{class, &storagev1.CSIStorageCapacity{
		Name: testVolumeNode, Namespace: "storage",
		StorageClassName: testStorageClass,
		NodeTopology:     &metav1.LabelSelector{MatchLabels: map[string]string{corev1.LabelHostname: testVolumeNode}},
		Capacity:         resource.NewQuantity(testVolumeFreeBytes, resource.BinarySI),
	}}
}

// volumeInspector watches a cluster whose one node is testVolumeNode.
func volumeInspector(t *testing.T, client kubernetes.Interface, namespace, deployment string) *cluster.Inspector {
	t.Helper()
	node := corev1.Node{
		Name: testVolumeNode, Labels: map[string]string{corev1.LabelHostname: testVolumeNode},
		Status: corev1.NodeStatus{
			NodeInfo:   corev1.NodeSystemInfo{OperatingSystem: "linux", Architecture: "amd64"},
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("sendInitialEvents") != "" {
			http.Error(w, "streaming lists are not supported", http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("watch") != "" {
			<-r.Context().Done()
			return
		}
		var list any
		switch r.URL.Path {
		case "/api/v1/nodes":
			list = &corev1.NodeList{
				Kind: "NodeList", APIVersion: "v1", ResourceVersion: "1", Items: []corev1.Node{node},
			}
		case "/api/v1/persistentvolumes":
			list = &corev1.PersistentVolumeList{Kind: "PersistentVolumeList", APIVersion: "v1", ResourceVersion: "1"}
		default:
			list = &corev1.PodList{Kind: "PodList", APIVersion: "v1", ResourceVersion: "1"}
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(list); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	inspector := cluster.NewInspector(client, namespace, deployment)
	if err := inspector.StartCapacity(t.Context(), &rest.Config{Host: server.URL}, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(inspector.StopCapacity)
	volumes := cluster.VolumeConfig{StorageClass: testStorageClass}
	if err := inspector.StartVolumes(t.Context(), &rest.Config{Host: server.URL}, volumes); err != nil {
		t.Fatal(err)
	}
	return inspector
}

func TestReadVolumeRoomTellsAFailedReadFromNoStorage(t *testing.T) {
	for name, test := range map[string]struct {
		class string
		read  bool
	}{
		"a storage class that does not exist": {class: testStorageClass},
		"a cluster without volumes":           {read: true},
	} {
		t.Run(name, func(t *testing.T) {
			a := &Agent{
				cfg:       &Config{VolumeStorageClass: test.class},
				inspector: volumeInspector(t, fake.NewClientset(), testAgentNamespace, ""),
			}
			room, read := a.readVolumeRoom(t.Context())
			if read != test.read || room.LargestFreeBytes != nil {
				t.Errorf("room = %v, read = %t; want no room, read = %t", room, read, test.read)
			}
		})
	}
}

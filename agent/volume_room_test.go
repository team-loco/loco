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
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/team-loco/loco/agent/pkg/cluster"
)

const (
	testStorageClass    = "disks"
	testVolumeFreeBytes = int64(5 << 30)
	testVolumeNode      = "node"
)

// testVolumeRoom is what a storage driver publishes for testVolumeNode with testVolumeFreeBytes free.
func testVolumeRoom() *storagev1.CSIStorageCapacity {
	return &storagev1.CSIStorageCapacity{
		Name: testVolumeNode, Namespace: "storage",
		StorageClassName: testStorageClass,
		NodeTopology:     &metav1.LabelSelector{MatchLabels: map[string]string{corev1.LabelHostname: testVolumeNode}},
		Capacity:         resource.NewQuantity(testVolumeFreeBytes, resource.BinarySI),
	}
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
		var list any = &corev1.PodList{Kind: "PodList", APIVersion: "v1", ResourceVersion: "1"}
		if r.URL.Path == "/api/v1/nodes" {
			list = &corev1.NodeList{
				Kind:            "NodeList",
				APIVersion:      "v1",
				ResourceVersion: "1",
				Items:           []corev1.Node{node},
			}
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
	return inspector
}

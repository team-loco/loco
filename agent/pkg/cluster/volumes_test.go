package cluster

import (
	"errors"
	"testing"

	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

const testStorageClass = "disks"

func segment(name, class, capacity, maximum string) *storagev1.CSIStorageCapacity {
	published := &storagev1.CSIStorageCapacity{
		Name: name, Namespace: "storage",
		StorageClassName: class,
	}
	if capacity != "" {
		published.Capacity = new(resource.MustParse(capacity))
	}
	if maximum != "" {
		published.MaximumVolumeSize = new(resource.MustParse(maximum))
	}
	return published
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
		"another class's space does not count": {
			published: []runtime.Object{segment("a", "other", "9Gi", "")},
		},
		"a node that has not reported yet": {
			published: []runtime.Object{segment("a", testStorageClass, "", "")},
		},
	} {
		t.Run(name, func(t *testing.T) {
			inspector := NewInspector(fake.NewClientset(test.published...), "", "")
			got, err := inspector.VolumeRoom(t.Context(), testStorageClass)
			if err != nil {
				t.Fatal(err)
			}
			if (got == nil) != (test.want == nil) || got != nil && *got != *test.want {
				t.Errorf("room = %v, want %v", got, test.want)
			}
		})
	}
}

func TestVolumeRoomReportsAFailedRead(t *testing.T) {
	refused := errors.New("refused")
	client := fake.NewClientset()
	client.PrependReactor("list", "csistoragecapacities",
		func(ktesting.Action) (bool, runtime.Object, error) { return true, nil, refused })
	if _, err := NewInspector(client, "", "").VolumeRoom(t.Context(), testStorageClass); !errors.Is(err, refused) {
		t.Errorf("error = %v, want %v", err, refused)
	}
}

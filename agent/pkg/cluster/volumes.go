package cluster

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// VolumeRoom is the size in bytes of the largest volume of the storage class that fits on one node right
// now, nil when the class's driver does not publish its free space.
func (i *Inspector) VolumeRoom(ctx context.Context, storageClass string) (*int64, error) {
	published, err := i.client.StorageV1().CSIStorageCapacities(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list storage capacity: %w", err)
	}
	var largest *int64
	for idx := range published.Items {
		segment := &published.Items[idx]
		// MaximumVolumeSize is what one disk can take where that is less than the free total.
		free := segment.MaximumVolumeSize
		if free == nil {
			free = segment.Capacity
		}
		if segment.StorageClassName != storageClass || free == nil {
			continue
		}
		if size := free.Value(); largest == nil || size > *largest {
			largest = &size
		}
	}
	return largest, nil
}

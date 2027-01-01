package cluster

import (
	"context"
	"fmt"
	"slices"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// VolumeRoom is the size in bytes of the largest volume of the storage class that fits right now on one
// node that accepts Loco's Pods, nil when the class's driver does not publish its free space.
func (i *Inspector) VolumeRoom(ctx context.Context, storageClass string) (*int64, error) {
	if err := i.capacityReady(ctx); err != nil {
		return nil, err
	}
	open := i.capacity.nodes.openPlaces()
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
		selector, err := metav1.LabelSelectorAsSelector(segment.NodeTopology)
		if err != nil {
			return nil, fmt.Errorf("read storage capacity %s/%s: %w", segment.Namespace, segment.Name, err)
		}
		size := int64(0)
		if slices.ContainsFunc(open, func(place labels.Set) bool { return selector.Matches(place) }) {
			size = free.Value()
		}
		if largest == nil || size > *largest {
			largest = &size
		}
	}
	return largest, nil
}

// openPlaces is the labels of each node that accepts Loco's Pods.
func (s *capacityStore) openPlaces() []labels.Set {
	s.mu.RLock()
	defer s.mu.RUnlock()
	places := make([]labels.Set, 0, len(s.records))
	for _, node := range s.records {
		if node.acceptsPods && node.platform != "" {
			places = append(places, node.labels)
		}
	}
	return places
}

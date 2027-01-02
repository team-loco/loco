package cluster

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/team-loco/loco/agent/pkg/kube"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
)

var errVolumesNotReady = errors.New("the watch of the cluster's disks has not synced")

// VolumeConfig is the storage that holds volumes.
type VolumeConfig struct {
	StorageClass string
	// ReservePercent is the share of each storage pool that volumes are never promised.
	ReservePercent int64
	// Placements reads the cluster's Placements from a synced cache.
	Placements client.Reader
}

// VolumeRoom is what new and growing volumes can take right now.
type VolumeRoom struct {
	// LargestFreeBytes is the largest volume that fits on one node that accepts Loco's Pods, nil when the class's
	// driver does not publish its free space.
	LargestFreeBytes *int64
	// Pools is nil for a class that reserves a volume's full size when it makes the disk.
	Pools *agentv1.VolumePools
}

type volumeWatch struct {
	cfg     VolumeConfig
	disks   corelisters.PersistentVolumeLister
	nodes   dynamic.Interface
	watches context.Context
	// missing holds each pool whose absence was logged, and the zero serverPool for a class without any.
	missing sync.Map
}

// StartVolumes watches the cluster's disks and returns once it knows them all. queries has the timeout of one
// request, which would cut a watch off.
func (i *Inspector) StartVolumes(ctx context.Context, queries *rest.Config, cfg VolumeConfig) error {
	nodes, err := dynamic.NewForConfig(queries)
	if err != nil {
		return fmt.Errorf("create the LVM node client: %w", err)
	}
	watches := rest.CopyConfig(queries)
	watches.Timeout = 0
	watchClient, err := kubernetes.NewForConfig(watches)
	if err != nil {
		return fmt.Errorf("create the disk client: %w", err)
	}
	return i.startVolumes(ctx, watchClient, nodes, cfg)
}

func (i *Inspector) startVolumes(
	ctx context.Context, clientset kubernetes.Interface, nodes dynamic.Interface, cfg VolumeConfig,
) error {
	ctx, onWatchError := kube.StopOnDeadWatch(ctx)
	disks := informers.NewSharedInformerFactory(clientset, 0).Core().V1().PersistentVolumes()
	informer := disks.Informer()
	if err := informer.SetWatchErrorHandlerWithContext(onWatchError); err != nil {
		return fmt.Errorf("watch disks: %w", err)
	}
	if err := informer.SetTransform(compactDisk); err != nil {
		return fmt.Errorf("watch disks: %w", err)
	}
	go informer.RunWithContext(ctx)
	if !cache.WaitForCacheSync(ctx.Done(), informer.HasSynced) {
		return fmt.Errorf("sync disks: %w", context.Cause(ctx))
	}
	i.volumes = &volumeWatch{cfg: cfg, disks: disks.Lister(), nodes: nodes, watches: ctx}
	return nil
}

// WaitVolumes blocks until ctx ends or the watch of the disks stops for good, and returns why.
func (i *Inspector) WaitVolumes(ctx context.Context) error {
	var stopped <-chan struct{}
	if i.volumes != nil {
		stopped = i.volumes.watches.Done()
	}
	select {
	case <-stopped:
		return context.Cause(i.volumes.watches)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// compactDisk keeps what the sizes of a pool's volumes are read from.
func compactDisk(object any) (any, error) {
	disk, ok := object.(*corev1.PersistentVolume)
	if !ok {
		return object, nil
	}
	compact := &corev1.PersistentVolume{
		Name: disk.Name, UID: disk.UID, ResourceVersion: disk.ResourceVersion,
		Spec: corev1.PersistentVolumeSpec{
			Capacity: disk.Spec.Capacity, StorageClassName: disk.Spec.StorageClassName,
			NodeAffinity: disk.Spec.NodeAffinity,
		},
		Status: corev1.PersistentVolumeStatus{Phase: disk.Status.Phase},
	}
	if claim := disk.Spec.ClaimRef; claim != nil {
		compact.Spec.ClaimRef = &corev1.ObjectReference{Namespace: claim.Namespace, Name: claim.Name}
	}
	if csi := disk.Spec.CSI; csi != nil {
		compact.Spec.CSI = &corev1.CSIPersistentVolumeSource{Driver: csi.Driver}
		if group, named := csi.VolumeAttributes[lvmGroupKey]; named {
			compact.Spec.CSI.VolumeAttributes = map[string]string{lvmGroupKey: group}
		}
	}
	return compact, nil
}

// VolumeRoom reads the free space of the storage class that holds volumes.
func (i *Inspector) VolumeRoom(ctx context.Context) (VolumeRoom, error) {
	if i.volumes == nil {
		return VolumeRoom{}, errVolumesNotReady
	}
	if err := i.capacityReady(ctx); err != nil {
		return VolumeRoom{}, err
	}
	name := i.volumes.cfg.StorageClass
	classes, err := i.client.StorageV1().StorageClasses().List(ctx, metav1.ListOptions{})
	if err != nil {
		return VolumeRoom{}, fmt.Errorf("list storage classes: %w", err)
	}
	index := slices.IndexFunc(classes.Items, func(class storagev1.StorageClass) bool { return class.Name == name })
	if index < 0 {
		return VolumeRoom{}, fmt.Errorf("%w: %s", errNoStorageClass, name)
	}
	class := &classes.Items[index]
	thin, err := readThinClass(class)
	if err != nil {
		return VolumeRoom{}, err
	}
	if thin == nil {
		largest, publishedErr := i.publishedRoom(ctx, name)
		return VolumeRoom{LargestFreeBytes: largest}, publishedErr
	}
	pools, err := i.volumePools(ctx, class, thin, classes.Items)
	if err != nil {
		return VolumeRoom{}, err
	}
	largest := int64(0)
	for _, pool := range pools.GetPools() {
		largest = max(largest, pool.GetRoomBytes())
	}
	return VolumeRoom{LargestFreeBytes: &largest, Pools: pools}, nil
}

// publishedRoom is the most free space the class's driver publishes for one node that accepts Loco's Pods, nil
// when it publishes none.
func (i *Inspector) publishedRoom(ctx context.Context, storageClass string) (*int64, error) {
	published, err := i.client.StorageV1().CSIStorageCapacities(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list storage capacity: %w", err)
	}
	open := i.capacity.nodes.openPlaces()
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
		for _, place := range open {
			if selector.Matches(place) {
				size = free.Value()
				break
			}
		}
		if largest == nil || size > *largest {
			largest = &size
		}
	}
	return largest, nil
}

// openPlaces is the labels of each node that accepts Loco's Pods, by its name.
func (s *capacityStore) openPlaces() map[string]labels.Set {
	s.mu.RLock()
	defer s.mu.RUnlock()
	places := make(map[string]labels.Set, len(s.records))
	for name, node := range s.records {
		if node.acceptsPods && node.platform != "" {
			places[name] = node.labels
		}
	}
	return places
}

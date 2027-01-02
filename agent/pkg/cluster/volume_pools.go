package cluster

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	"github.com/team-loco/loco/k8sapi/volumepool"
)

var errNoStorageClass = errors.New("the storage class does not exist")

// serverPool names one pool on one server.
type serverPool struct{ server, pool string }

// volumePools reads the pools of the class and what their volumes were promised.
func (i *Inspector) volumePools(
	ctx context.Context, class *storagev1.StorageClass, thin *volumepool.Class, classes []storagev1.StorageClass,
) (*agentv1.VolumePools, error) {
	nodes, err := i.volumes.nodes.Resource(volumepool.Nodes).List(ctx, metav1.ListOptions{ResourceVersion: "0"})
	if err != nil {
		return nil, fmt.Errorf("list LVM nodes: %w", err)
	}
	disks, placed, err := i.countDisks(ctx, classes)
	if err != nil {
		return nil, err
	}
	open := i.capacity.nodes.openPlaces()
	report := &agentv1.VolumePools{PlacedBytes: placed}
	for idx := range nodes.Items {
		pools, err := thin.Pools(&nodes.Items[idx], disks, i.volumes.cfg.ReservePercent)
		if err != nil {
			return nil, fmt.Errorf("read the pools of a server: %w", err)
		}
		place, takesVolumes := open[nodes.Items[idx].GetName()]
		takesVolumes = takesVolumes && allowsPlace(class.AllowedTopologies, place)
		for _, pool := range pools {
			entry := &clusterv1.VolumePool{
				Server: pool.Server, Name: pool.Name, SizeBytes: pool.Size, UsedBytes: pool.Used,
				PromisedBytes: pool.Promised, ReserveBytes: pool.Reserved,
			}
			if takesVolumes {
				entry.RoomBytes = pool.Room()
			}
			i.volumes.logMissing(ctx, serverPool{pool.Server, pool.Name}, pool.Size == 0)
			report.Pools = append(report.Pools, entry)
		}
	}
	i.volumes.logMissing(ctx, serverPool{}, len(report.GetPools()) == 0)
	slices.SortFunc(report.GetPools(), func(a, b *clusterv1.VolumePool) int {
		return cmp.Or(strings.Compare(a.GetServer(), b.GetServer()), strings.Compare(a.GetName(), b.GetName()))
	})
	return report, nil
}

// countDisks adds up the disks in each pool, and the sizes of the volumes with a Placement that have a disk on any
// storage.
func (i *Inspector) countDisks(
	ctx context.Context, classes []storagev1.StorageClass,
) (*volumepool.Disks, int64, error) {
	all, err := i.volumes.disks.List(labels.Everything())
	if err != nil {
		return nil, 0, fmt.Errorf("list disks: %w", err)
	}
	// The API counts a volume as long as it has a Placement.
	placements := &locoControllerV1.PlacementList{}
	if err = i.volumes.cfg.Placements.List(ctx, placements, client.UnsafeDisableDeepCopy); err != nil {
		return nil, 0, fmt.Errorf("list Placements: %w", err)
	}
	volumes := make(map[client.ObjectKey]bool)
	for idx := range placements.Items {
		if placements.Items[idx].Spec.Type == locoControllerV1.ResourceTypeVolume {
			volumes[client.ObjectKeyFromObject(&placements.Items[idx])] = true
		}
	}
	disks, err := volumepool.NewDisks(classes)
	if err != nil {
		return nil, 0, fmt.Errorf("read the storage classes: %w", err)
	}
	placed := int64(0)
	for _, disk := range all {
		owner := ptr.Deref(disk.Spec.ClaimRef, corev1.ObjectReference{})
		if owner.Namespace == locoControllerV1.VolumeCopyNamespace {
			// The API takes off the size of a volume that waits for its restored disk.
			continue
		}
		size := disk.Spec.Capacity.Storage().Value()
		disks.Add(disk, size)
		volume := client.ObjectKey{
			Namespace: owner.Namespace, Name: locoControllerV1.VolumePlacementName(owner.Name),
		}
		if disk.Status.Phase == corev1.VolumeBound && volumes[volume] {
			placed += size
		}
	}
	return disks, placed, nil
}

// allowsPlace is whether a class that is limited to some nodes makes disks on this one.
func allowsPlace(allowed []corev1.TopologySelectorTerm, place labels.Set) bool {
	return len(allowed) == 0 || slices.ContainsFunc(allowed, func(term corev1.TopologySelectorTerm) bool {
		return !slices.ContainsFunc(term.MatchLabelExpressions, func(e corev1.TopologySelectorLabelRequirement) bool {
			return !slices.Contains(e.Values, place.Get(e.Key))
		})
	})
}

// logMissing says once that a pool is missing, and again after it was there. The zero pool stands for the volume
// groups of the class on every server.
func (w *volumeWatch) logMissing(ctx context.Context, pool serverPool, missing bool) {
	if !missing {
		w.missing.Delete(pool)
		return
	}
	if _, logged := w.missing.LoadOrStore(pool, true); logged {
		return
	}
	if pool == (serverPool{}) {
		slog.WarnContext(ctx, "no server has a volume group that the storage class names, so no volume fits; "+
			"check the class's volgroup or vgpattern", "storageClass", w.cfg.StorageClass)
		return
	}
	slog.WarnContext(ctx, "OpenEBS LVM reports no storage pool for volumes on a server, so no volume fits there; "+
		"create the pool, or update OpenEBS LVM to 1.8.0 or later, the first version that reports pools",
		"server", pool.server, "pool", pool.pool)
}

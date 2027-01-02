package controller

import (
	"context"
	"fmt"
	"slices"
	"sync"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/team-loco/loco/k8sapi/volumepool"
)

// volumeGrows holds the sizes asked of claims that the cache can still show with an earlier one.
type volumeGrows struct {
	mu    sync.Mutex
	asked map[types.UID]int64
}

func (g *volumeGrows) record(claim *corev1.PersistentVolumeClaim) {
	if g.asked == nil {
		g.asked = map[types.UID]int64{}
	}
	g.asked[claim.UID] = claim.Spec.Resources.Requests.Storage().Value()
}

// size is what the cached claim asks for, or was asked to grow to.
func (g *volumeGrows) size(claim *corev1.PersistentVolumeClaim) int64 {
	cached := claim.Spec.Resources.Requests.Storage().Value()
	if asked := g.asked[claim.UID]; asked > cached {
		return asked
	}
	delete(g.asked, claim.UID)
	return cached
}

// poolRoom is what the pool that holds the claim's disk can still promise. shared is false for a class that reserves
// a volume's full size. volumeGrows is locked.
func (r *PlacementReconciler) poolRoom(
	ctx context.Context,
	claim *corev1.PersistentVolumeClaim,
) (shared bool, room int64, err error) {
	var classes storagev1.StorageClassList
	if err = r.APIReader.List(ctx, &classes); err != nil {
		return false, 0, fmt.Errorf("list storage classes: %w", err)
	}
	index := slices.IndexFunc(classes.Items, func(class storagev1.StorageClass) bool {
		return class.Name == ptr.Deref(claim.Spec.StorageClassName, "")
	})
	if index < 0 {
		return false, 0, nil
	}
	class, err := volumepool.ReadClass(&classes.Items[index])
	if err != nil {
		return false, 0, fmt.Errorf("read the claim's storage class: %w", err)
	}
	if class == nil {
		return false, 0, nil
	}
	disk := &corev1.PersistentVolume{}
	if err = r.APIReader.Get(ctx, client.ObjectKey{Name: claim.Spec.VolumeName}, disk); err != nil {
		return true, 0, fmt.Errorf("get disk %s: %w", claim.Spec.VolumeName, err)
	}
	disks, err := r.countDisks(ctx, classes.Items)
	if err != nil {
		return true, 0, err
	}
	nodes := &unstructured.UnstructuredList{}
	nodes.SetGroupVersionKind(volumepool.Nodes.GroupVersion().WithKind("LVMNodeList"))
	if err = r.APIReader.List(ctx, nodes); err != nil {
		return true, 0, fmt.Errorf("list LVM nodes: %w", err)
	}
	server, name := volumepool.PoolOf(disk)
	for i := range nodes.Items {
		if nodes.Items[i].GetName() != server {
			continue
		}
		pools, err := class.Pools(&nodes.Items[i], disks, r.VolumeReservePercent)
		if err != nil {
			return true, 0, fmt.Errorf("read the pools of a server: %w", err)
		}
		for _, pool := range pools {
			if pool.Name == name {
				return true, pool.Room(), nil
			}
		}
	}
	return true, 0, nil
}

// countDisks counts every disk with the larger of its size and what its claim asks for.
func (r *PlacementReconciler) countDisks(
	ctx context.Context,
	classes []storagev1.StorageClass,
) (*volumepool.Disks, error) {
	var claims corev1.PersistentVolumeClaimList
	if err := r.List(ctx, &claims, client.UnsafeDisableDeepCopy); err != nil {
		return nil, fmt.Errorf("list claims: %w", err)
	}
	asked := make(map[string]int64, len(claims.Items))
	for i := range claims.Items {
		asked[claims.Items[i].Spec.VolumeName] = r.volumeGrows.size(&claims.Items[i])
	}
	var all corev1.PersistentVolumeList
	if err := r.List(ctx, &all, client.UnsafeDisableDeepCopy); err != nil {
		return nil, fmt.Errorf("list disks: %w", err)
	}
	disks, err := volumepool.NewDisks(classes)
	if err != nil {
		return nil, fmt.Errorf("read the storage classes: %w", err)
	}
	for i := range all.Items {
		disk := &all.Items[i]
		disks.Add(disk, max(disk.Spec.Capacity.Storage().Value(), asked[disk.Name]))
	}
	return disks, nil
}

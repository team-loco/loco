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

// volumeGrows holds the sizes asked of claims that the cache still shows with an earlier one.
type volumeGrows struct {
	mu    sync.Mutex
	asked map[types.UID]int64
}

func (g *volumeGrows) record(claim types.UID, size int64) {
	if g.asked == nil {
		g.asked = map[types.UID]int64{}
	}
	g.asked[claim] = size
}

// forgetSeen drops the sizes the cached claims show, and those of claims that are gone.
func (g *volumeGrows) forgetSeen(claims []corev1.PersistentVolumeClaim) {
	if len(g.asked) == 0 {
		return
	}
	unseen := map[types.UID]int64{}
	for i := range claims {
		asked, recorded := g.asked[claims[i].UID]
		if recorded && asked > claims[i].Spec.Resources.Requests.Storage().Value() {
			unseen[claims[i].UID] = asked
		}
	}
	g.asked = unseen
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
	server, name := volumepool.PoolOf(disk)
	disks, err := r.countDisks(ctx, classes.Items)
	if err != nil {
		return true, 0, err
	}
	nodes := &unstructured.UnstructuredList{}
	nodes.SetGroupVersionKind(volumepool.Nodes.GroupVersion().WithKind("LVMNodeList"))
	if err = r.APIReader.List(ctx, nodes); err != nil {
		return true, 0, fmt.Errorf("list LVM nodes: %w", err)
	}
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

// poolClaim is what a claim takes from a server.
type poolClaim struct {
	size  int64
	class string
	// node is where Kubernetes makes the claim's disk.
	node string
	// clone marks the disk that a backup reads, which shares its blocks with the original.
	clone bool
}

// countDisks counts every disk with the larger of its size and what its claim asks for, and the claims whose disk a
// server is about to make.
func (r *PlacementReconciler) countDisks(
	ctx context.Context,
	classes []storagev1.StorageClass,
) (*volumepool.Disks, error) {
	claims, err := r.poolClaims(ctx)
	if err != nil {
		return nil, err
	}
	var all corev1.PersistentVolumeList
	if err = r.List(ctx, &all, client.UnsafeDisableDeepCopy); err != nil {
		return nil, fmt.Errorf("list disks: %w", err)
	}
	disks, err := volumepool.NewDisks(classes)
	if err != nil {
		return nil, fmt.Errorf("read the storage classes: %w", err)
	}
	for i := range all.Items {
		disk := &all.Items[i]
		owner := ptr.Deref(disk.Spec.ClaimRef, corev1.ObjectReference{})
		key := client.ObjectKey{Namespace: owner.Namespace, Name: owner.Name}
		claim := claims[key]
		delete(claims, key)
		if !claim.clone {
			disks.Add(disk, max(disk.Spec.Capacity.Storage().Value(), claim.size))
		}
	}
	for _, claim := range claims {
		if !claim.clone {
			disks.AddWaiting(claim.class, claim.node, claim.size)
		}
	}
	return disks, nil
}

// poolClaims is what the claims of volumes, backups and restores take.
func (r *PlacementReconciler) poolClaims(ctx context.Context) (map[client.ObjectKey]poolClaim, error) {
	var volumes, copies corev1.PersistentVolumeClaimList
	if err := r.List(ctx, &volumes, client.UnsafeDisableDeepCopy); err != nil {
		return nil, fmt.Errorf("list claims: %w", err)
	}
	// The cache holds no claims of backups and restores.
	if err := r.APIReader.List(ctx, &copies, client.InNamespace(volumeCopyNamespace)); err != nil {
		return nil, fmt.Errorf("list the claims of copies: %w", err)
	}
	r.volumeGrows.forgetSeen(volumes.Items)
	claims := make(map[client.ObjectKey]poolClaim, len(volumes.Items)+len(copies.Items))
	for _, list := range [][]corev1.PersistentVolumeClaim{volumes.Items, copies.Items} {
		for i := range list {
			claim := &list[i]
			if claim.Status.Phase == corev1.ClaimLost {
				continue
			}
			claims[client.ObjectKeyFromObject(claim)] = poolClaim{
				size:  max(claim.Spec.Resources.Requests.Storage().Value(), r.volumeGrows.asked[claim.UID]),
				class: ptr.Deref(claim.Spec.StorageClassName, ""),
				node:  claim.Annotations[annotationSelectedNode],
				clone: claim.Spec.DataSource != nil,
			}
		}
	}
	return claims, nil
}

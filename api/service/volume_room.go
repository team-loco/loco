package service

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/advisorylock"
	"github.com/team-loco/loco/api/pkg/appdomain"
)

// volumeRooms is the largest volume that fits in each cluster whose volumes share a pool on every server.
type volumeRooms map[uuid.UUID]int64

func readVolumeRooms(ctx context.Context, q genDb.Querier, clusterIDs []uuid.UUID) (volumeRooms, error) {
	rows, err := q.ListClusterVolumeRoom(ctx, clusterIDs)
	if err != nil {
		return nil, fmt.Errorf("list the clusters' room for volumes: %w", err)
	}
	rooms := make(volumeRooms, len(rows))
	for _, row := range rows {
		rooms[row.ClusterID] = row.RoomBytes
	}
	return rooms, nil
}

// largest is the largest volume that fits in the cluster, which is what it published unless its volumes share pools.
func (r volumeRooms) largest(clusterID uuid.UUID, published *int64) *int64 {
	if room, shared := r[clusterID]; shared {
		return &room
	}
	return published
}

// volumeClusters is regionClusters with what each cluster has room for, which only a file with volumes needs.
func volumeClusters(
	ctx context.Context, q genDb.Querier, eligible []genDb.ListEligibleClustersRow, needed bool,
) ([]appdomain.Cluster, error) {
	clusters := regionClusters(eligible)
	if !needed {
		return clusters, nil
	}
	ids := make([]uuid.UUID, 0, len(eligible))
	for _, cluster := range eligible {
		ids = append(ids, cluster.ID)
	}
	rooms, err := readVolumeRooms(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	for i, id := range ids {
		clusters[i].VolumeLargestFreeBytes = rooms.largest(id, clusters[i].VolumeLargestFreeBytes)
	}
	return clusters, nil
}

// setVolumeRooms gives each volume what its cluster has room for.
func setVolumeRooms(ctx context.Context, q genDb.Querier, volumes []genDb.ListEnvironmentVolumesRow) error {
	var ids []uuid.UUID
	for _, volume := range volumes {
		if volume.ClusterID != nil && !slices.Contains(ids, *volume.ClusterID) {
			ids = append(ids, *volume.ClusterID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rooms, err := readVolumeRooms(ctx, q, ids)
	if err != nil {
		return err
	}
	for i, volume := range volumes {
		if volume.ClusterID != nil {
			volumes[i].VolumeLargestFreeBytes = rooms.largest(*volume.ClusterID, volume.VolumeLargestFreeBytes)
		}
	}
	return nil
}

// lockVolumeRoom reads the largest volume that fits in the cluster. Its lock makes concurrent creates and resizes
// count each other.
func lockVolumeRoom(
	ctx context.Context, qtx *genDb.Queries, clusterID uuid.UUID, published *int64,
) (*int64, error) {
	if err := lockClusterVolumes(ctx, qtx, clusterID); err != nil {
		return nil, err
	}
	rooms, err := readVolumeRooms(ctx, qtx, []uuid.UUID{clusterID})
	if err != nil {
		return nil, err
	}
	return rooms.largest(clusterID, published), nil
}

// lockVolumeRooms takes lockVolumeRoom's lock on the cluster of each region, in region order. A transaction that
// creates volumes in several regions calls it first, which keeps two of them from deadlocking.
func (p *StoragePlacer) lockVolumeRooms(ctx context.Context, qtx *genDb.Queries, regions []string) error {
	clusters, err := eligibleClusters(ctx, qtx, p.clusterSilentAfter, p.defaults.TargetPlatform)
	if err != nil {
		return err
	}
	for _, cluster := range clusters {
		if !slices.Contains(regions, cluster.Region) {
			continue
		}
		if err = lockClusterVolumes(ctx, qtx, cluster.ID); err != nil {
			return err
		}
	}
	return nil
}

func lockClusterVolumes(ctx context.Context, qtx *genDb.Queries, clusterID uuid.UUID) error {
	if err := qtx.LockClusterCapacity(ctx, genDb.LockClusterCapacityParams{
		Class: advisorylock.ClusterVolumes, ClusterID: clusterID,
	}); err != nil {
		return fmt.Errorf("lock the cluster's room for volumes: %w", err)
	}
	return nil
}

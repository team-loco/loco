package clickhouse

import (
	"context"
	"fmt"
	"time"
)

// The metrics of a cluster's object store: RustFS's own, and the cluster's of its StatefulSet.
const (
	storeSize         = "rustfs_cluster_capacity_usable_total_bytes"
	storeFree         = "rustfs_cluster_capacity_free_bytes"
	storeOfflineDisks = "rustfs_cluster_health_drives_offline_count"
	storeWritable     = "rustfs_cluster_erasure_set_write_health"
	storeDesiredPods  = "k8s.statefulset.desired_pods"
	storeReadyPods    = "k8s.statefulset.ready_pods"
	// storeStatefulSet is the name the worker chart gives the StatefulSet (loco-worker.objectStore).
	storeStatefulSet = "loco-object-store"
)

// ObjectStore is the state of one cluster's object store.
type ObjectStore struct {
	// SizeBytes is what the store holds after its redundancy, 0 when it reported none.
	SizeBytes, UsedBytes int64
	// MeasuredAt is when the size was measured.
	MeasuredAt             time.Time
	OfflineDisks           int64
	DesiredPods, ReadyPods int64
	// Unwritable is whether some of the store has too few disks left to store an object.
	Unwritable bool
}

// Down reports whether the store has no ready pod or cannot store an object.
func (s ObjectStore) Down() bool {
	stopped := s.DesiredPods > 0 && s.ReadyPods == 0
	return stopped || s.Unwritable
}

// ObjectStores reads each cluster's object store: its pods from the newest metrics since podsSince, and the rest
// from the store's own newest metrics since storeSince. Every pod reports the whole store, so the newest sample of
// any pod counts.
func (c *Client) ObjectStores(ctx context.Context, podsSince, storeSince time.Time) (map[string]ObjectStore, error) {
	b := &positionalBinder{}
	store := systemSamples(b, storeSince, storeSize, storeFree, storeOfflineDisks, storeWritable)
	pods := systemSamples(b, podsSince, storeDesiredPods, storeReadyPods)
	query := fmt.Sprintf(`SELECT ClusterId,
 toInt64(anyIf(Newest, MetricName = '%[1]s')) AS Size,
 Size - toInt64(anyIf(Newest, MetricName = '%[2]s')) AS Used,
 maxIf(At, MetricName = '%[1]s'),
 toInt64(anyIf(Newest, MetricName = '%[3]s')),
 toInt64(anyIf(Newest, MetricName = '%[5]s')), toInt64(anyIf(Newest, MetricName = '%[6]s')),
 countIf(MetricName = '%[4]s' AND Newest = 0) > 0
 FROM (SELECT ClusterId, MetricName, argMax(Value, TimeUnix) AS Newest, max(TimeUnix) AS At
 FROM otel_metrics_gauge WHERE (%[7]s) OR (%[8]s AND ResourceAttributes['k8s.statefulset.name'] = '%[9]s')
 GROUP BY ClusterId, MetricName, cityHash64(mapSort(Attributes)))
 GROUP BY ClusterId
 SETTINGS max_execution_time = %[10]d`,
		storeSize, storeFree, storeOfflineDisks, storeWritable, storeDesiredPods, storeReadyPods,
		store, pods, storeStatefulSet, c.timeoutSeconds())
	rows, err := c.query(ctx, "ObjectStores", query, b.args...)
	if err != nil {
		return nil, fmt.Errorf("query object stores: %w", err)
	}
	defer rows.Close()
	stores := map[string]ObjectStore{}
	for rows.Next() {
		var cluster string
		var s ObjectStore
		if err = rows.Scan(&cluster, &s.SizeBytes, &s.UsedBytes, &s.MeasuredAt, &s.OfflineDisks, &s.DesiredPods,
			&s.ReadyPods, &s.Unwritable); err != nil {
			return nil, fmt.Errorf("scan object stores: %w", err)
		}
		stores[cluster] = s
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate object stores: %w", err)
	}
	return stores, nil
}

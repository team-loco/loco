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

// How old the newest metrics may be: of the StatefulSet, which reports every minute, and of the store itself, three
// of the longest interval the worker chart takes for objectStore.metricsIntervalSeconds.
const (
	storePodsWindow = 5 * time.Minute
	storeWindow     = 3 * time.Hour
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

// ObjectStoreState is how well a store works.
type ObjectStoreState int

const (
	// ObjectStoreUnknown is a store that no recent metric says is running.
	ObjectStoreUnknown ObjectStoreState = iota
	ObjectStoreOK
	// ObjectStoreDegraded works without some of its pods or disks.
	ObjectStoreDegraded
	// ObjectStoreDown has no ready pod or cannot store an object.
	ObjectStoreDown
)

func (s ObjectStore) State() ObjectStoreState {
	stopped := s.DesiredPods > 0 && s.ReadyPods == 0
	switch {
	case stopped || s.Unwritable:
		return ObjectStoreDown
	case s.DesiredPods == 0:
		return ObjectStoreUnknown
	case s.ReadyPods < s.DesiredPods || s.OfflineDisks > 0:
		return ObjectStoreDegraded
	default:
		return ObjectStoreOK
	}
}

// UsedShare is the part of the store in use, and false for a store that is down or has not measured its size.
func (s ObjectStore) UsedShare() (float64, bool) {
	if s.SizeBytes == 0 || s.State() == ObjectStoreDown {
		return 0, false
	}
	return float64(s.UsedBytes) / float64(s.SizeBytes), true
}

// ObjectStores reads each cluster's object store as its newest metrics at now show it. Every pod reports the whole
// store, so the newest sample of any pod counts.
func (c *Client) ObjectStores(ctx context.Context, now time.Time) (map[string]ObjectStore, error) {
	b := &positionalBinder{}
	store := systemSamples(b, now.Add(-storeWindow), storeSize, storeFree, storeOfflineDisks, storeWritable)
	pods := systemSamples(b, now.Add(-storePodsWindow), storeDesiredPods, storeReadyPods)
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

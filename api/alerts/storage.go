package alerts

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/capacity"
	"github.com/team-loco/loco/api/storagecount"
	chClient "github.com/team-loco/loco/internal/clickhouse"
)

// The words for what an alert counts.
const (
	kindVolume = "volume"
	kindBucket = "bucket"
)

// storageProblemRules is the alert on each problem of the storage_problems view.
var storageProblemRules = []struct {
	name, severity, problem, kind, cause string
}{
	{"VolumeLost", severityCritical, "volume_lost", kindVolume, "The disk is gone"},
	{"VolumeNotCreated", severityWarning, "volume_not_created", kindVolume, "The cluster could not create a disk"},
	{
		"VolumeNotUpdated",
		severityWarning,
		"volume_not_updated",
		kindVolume,
		"The cluster could not change the disk",
	},
	{"VolumeUnreachable", severityWarning, "volume_unreachable", kindVolume, "No server can run the service"},
	{"VolumeRestoreFailing", severityWarning, "restore_failed", kindVolume, "The restore from a backup failed"},
	{
		"VolumeBackupFailing", severityWarning, "backup_failed", kindVolume,
		"A backup failed or left temporary disks behind",
	},
	{
		"VolumeBackupOverdue", severityWarning, "backup_overdue", kindVolume,
		"The last two days brought no daily backup",
	},
	{"BucketNotReady", severityWarning, "bucket_not_ready", kindBucket, "The cluster could not set up the bucket"},
}

// storageRules alert once per cluster on each problem of the storage_problems view, on volumes without backups and
// on volume pools.
func (e *Evaluator) storageRules() []rule {
	rules := make([]rule, 0, len(storageProblemRules)+5)
	rules = append(rules,
		rule{name: "VolumeBackupsOff", severity: severityWarning, reported: true, eval: volumesWithoutBackups},
		rule{name: "VolumePoolNearFull", severity: severityCritical, reported: true, eval: e.volumePoolsNearFull},
		rule{name: "VolumePoolOverpromised", severity: severityWarning, reported: true, eval: volumePoolsOverpromised},
		rule{name: "StorageCountStale", severity: severityWarning, eval: storageCountsStale},
		rule{name: "VolumePoolMissing", severity: severityWarning, reported: true, eval: volumePoolsMissing},
	)
	for _, p := range storageProblemRules {
		rules = append(rules, rule{name: p.name, severity: p.severity, reported: true,
			eval: func(_ context.Context, ev evaluation) ([]sample, error) {
				return recentCounts(ev, func(
					_ genDb.ListClusterStorageRow, problems []storagecount.Problem, cluster string,
				) *sample {
					for _, found := range problems {
						if found.Problem == p.problem {
							return &sample{
								value: float64(found.Count), summary: storageSummary(p.cause, p.kind, cluster, found),
							}
						}
					}
					return nil
				})
			}})
	}
	return rules
}

// storageCountsStale holds for each cluster whose counts fail or never began.
func storageCountsStale(_ context.Context, ev evaluation) ([]sample, error) {
	rows, err := ev.clusterStorage()
	if err != nil {
		return nil, err
	}
	var samples []sample
	for _, row := range rows {
		age, stale := storagecount.Stale(row.CountedAt, row.CreatedAt, ev.now)
		if !stale {
			continue
		}
		id := row.ID.String()
		samples = append(samples, sample{
			labels: map[string]string{labelCluster: id}, value: age.Seconds(),
			summary: fmt.Sprintf("Loco has not counted the volumes and buckets of cluster %s for %.0f minutes",
				ev.clusters.name(id), age.Minutes()),
		})
	}
	return samples, nil
}

// recentCounts returns the sample check finds for each cluster's storage count. A cluster without a recent count is
// unknown.
func recentCounts(
	ev evaluation,
	check func(row genDb.ListClusterStorageRow, problems []storagecount.Problem, cluster string) *sample,
) ([]sample, error) {
	rows, err := ev.clusterStorage()
	if err != nil {
		return nil, err
	}
	var samples []sample
	for _, row := range rows {
		id := row.ID.String()
		found := &sample{unknown: true}
		if storagecount.Recent(row.CountedAt, ev.now) {
			problems, err := storagecount.Problems(row.Problems)
			if err != nil {
				return nil, fmt.Errorf("cluster %s: %w", id, err)
			}
			found = check(row, problems, ev.clusters.name(id))
		}
		if found != nil {
			found.labels = map[string]string{labelCluster: id}
			samples = append(samples, *found)
		}
	}
	return samples, nil
}

// storageSummary is one line with the cause, how many volumes or buckets have it, and the names of up to two.
func storageSummary(cause, kind, cluster string, found storagecount.Problem) string {
	names := strings.Join(found.Examples, " and ")
	lead := ": "
	if found.Count > int64(len(found.Examples)) {
		lead = ", such as "
	}
	return fmt.Sprintf("%s for %s in cluster %s%s%s", cause, counted(found.Count, kind), cluster, lead, names)
}

func counted(n int64, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func volumesWithoutBackups(_ context.Context, ev evaluation) ([]sample, error) {
	return recentCounts(ev, func(row genDb.ListClusterStorageRow, _ []storagecount.Problem, cluster string) *sample {
		if !row.BackupsOff {
			return nil
		}
		return &sample{value: 1, summary: fmt.Sprintf("Cluster %s holds volumes and makes no backups", cluster)}
	})
}

// VolumePoolNearFull reports whether the files in a pool take the share of it at which Loco alerts.
func (c Config) VolumePoolNearFull(pool capacity.VolumePool) bool {
	return pool.UsedShare() >= share(c.VolumePoolPercent)
}

// ObjectStoreNearFull reports whether the files in a store take the share of it at which Loco alerts.
func (c Config) ObjectStoreNearFull(store chClient.ObjectStore) bool {
	used, known := store.UsedShare()
	return known && used >= share(c.ObjectStorePercent)
}

func (e *Evaluator) volumePoolsNearFull(_ context.Context, ev evaluation) ([]sample, error) {
	return volumePools(
		ev,
		"A volume pool is nearly full",
		"%.0f%% full",
		func(pool capacity.VolumePool) (float64, bool) {
			return pool.UsedShare(), e.cfg.VolumePoolNearFull(pool)
		},
	)
}

// volumePoolsOverpromised holds for each cluster with a pool whose volumes may grow past what it holds outside its
// reserve.
func volumePoolsOverpromised(_ context.Context, ev evaluation) ([]sample, error) {
	return volumePools(ev, "The volumes' sizes exceed the volume pool", "%.0f%% promised",
		func(pool capacity.VolumePool) (float64, bool) {
			return pool.PromisedShare(), pool.Overpromised()
		})
}

// volumePools returns one sample for each cluster with a pool that check finds, with the number of servers and the
// worst of their pools. A pool of size 0 has not been made.
func volumePools(
	ev evaluation,
	cause, state string,
	check func(capacity.VolumePool) (float64, bool),
) ([]sample, error) {
	var samples []sample
	for _, row := range ev.clusters.rows {
		pools, err := reportedPools(row)
		if err != nil {
			return nil, err
		}
		servers := map[string]bool{}
		var worst capacity.VolumePool
		var highest float64
		for _, pool := range pools {
			if pool.Size == 0 {
				continue
			}
			value, found := check(pool)
			if !found {
				continue
			}
			servers[pool.Server] = true
			if value > highest {
				worst, highest = pool, value
			}
		}
		if len(servers) == 0 {
			continue
		}
		samples = append(samples, sample{
			labels: map[string]string{labelCluster: row.ID.String()},
			value:  highest,
			summary: fmt.Sprintf("%s on %s in cluster %s; the worst is %s on %s, "+state, cause,
				counted(int64(len(servers)), "server"), ev.clusters.name(row.ID.String()), worst.Name, worst.Server,
				highest*percent),
		})
	}
	return samples, nil
}

// volumePoolsMissing holds for each cluster whose volumes share pools and that has a server without one, or no
// server that can hold one.
func volumePoolsMissing(_ context.Context, ev evaluation) ([]sample, error) {
	var samples []sample
	for _, row := range ev.clusters.rows {
		pools, err := reportedPools(row)
		if err != nil {
			return nil, err
		}
		servers, missing := capacity.MissingPools(pools)
		if !missing {
			continue
		}
		cluster := ev.clusters.name(row.ID.String())
		found := sample{
			labels:  map[string]string{labelCluster: row.ID.String()},
			value:   float64(len(servers)),
			summary: fmt.Sprintf("No server of cluster %s has a volume group for volumes", cluster),
		}
		if len(servers) > 0 {
			found.summary = fmt.Sprintf("The storage driver reports no volume pool on %s in cluster %s, such as %s",
				counted(int64(len(servers)), "server"), cluster, servers[0])
		}
		samples = append(samples, found)
	}
	return samples, nil
}

// reportedPools is the cluster's volume pools, nil when it is removed or its volumes share none.
func reportedPools(row genDb.ListAdminClustersRow) ([]capacity.VolumePool, error) {
	if row.RemovedAt != nil || row.VolumePools == nil {
		return nil, nil
	}
	var pools []capacity.VolumePool
	if err := json.Unmarshal(row.VolumePools, &pools); err != nil {
		return nil, fmt.Errorf("decode volume pools of cluster %s: %w", row.ID, err)
	}
	return pools, nil
}

// objectStoresDown holds for each object store without a ready pod, or that reports it can store nothing.
func (*Evaluator) objectStoresDown(_ context.Context, ev evaluation) ([]sample, error) {
	return objectStores(ev, func(store chClient.ObjectStore, cluster string) *sample {
		if store.State() == chClient.ObjectStoreUnknown {
			return &sample{unknown: true}
		}
		if store.State() != chClient.ObjectStoreDown {
			return nil
		}
		return &sample{
			value: float64(store.ReadyPods),
			summary: fmt.Sprintf("The object store of cluster %s takes no uploads; %d of its %d pods are ready",
				cluster, store.ReadyPods, store.DesiredPods),
		}
	})
}

// objectStoresDegraded holds for each object store that works without some of its pods or disks.
func (*Evaluator) objectStoresDegraded(_ context.Context, ev evaluation) ([]sample, error) {
	return objectStores(ev, func(store chClient.ObjectStore, cluster string) *sample {
		if store.State() == chClient.ObjectStoreUnknown {
			return &sample{unknown: true}
		}
		if store.State() != chClient.ObjectStoreDegraded {
			return nil
		}
		return &sample{
			value: float64(store.OfflineDisks),
			summary: fmt.Sprintf("The object store of cluster %s has %d of its %d pods ready and %s offline",
				cluster, store.ReadyPods, store.DesiredPods, counted(store.OfflineDisks, "disk")),
		}
	})
}

// objectStoresNearFull cannot tell for a store that is down or has not measured its size.
func (e *Evaluator) objectStoresNearFull(_ context.Context, ev evaluation) ([]sample, error) {
	return objectStores(ev, func(store chClient.ObjectStore, cluster string) *sample {
		used, known := store.UsedShare()
		if !known {
			return &sample{unknown: true}
		}
		if !e.cfg.ObjectStoreNearFull(store) {
			return nil
		}
		return &sample{
			value:   used,
			summary: fmt.Sprintf("The object store of cluster %s is %.0f%% full", cluster, used*percent),
		}
	})
}

// objectStores returns the sample check finds for each cluster's object store, with the cluster as its label.
func objectStores(ev evaluation, check func(store chClient.ObjectStore, cluster string) *sample) ([]sample, error) {
	stores, err := ev.objectStores()
	if err != nil {
		return nil, err
	}
	var samples []sample
	for id, store := range stores {
		if found := check(store, ev.clusters.name(id)); found != nil {
			found.labels = map[string]string{labelCluster: id}
			samples = append(samples, *found)
		}
	}
	return samples, nil
}

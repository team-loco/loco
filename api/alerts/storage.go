package alerts

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/capacity"
	chClient "github.com/team-loco/loco/internal/clickhouse"
)

// storeWindow is how old an object store's newest metrics may be: RustFS exports them every five minutes.
const storeWindow = 15 * time.Minute

const bytesPerGiB = 1 << 30

// The words for what an alert counts.
const (
	kindVolume = "volume"
	kindBucket = "bucket"
)

// storageRules alert once per cluster on each problem of the storage_problems view, and on volumes without backups.
func (e *Evaluator) storageRules() []rule {
	problems := []struct {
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
		{"VolumeUnreachable", severityCritical, "volume_unreachable", kindVolume, "No server can run the service"},
		{"VolumeRestoreFailing", severityWarning, "restore_failed", kindVolume, "The restore from a backup failed"},
		{"VolumeBackupFailing", severityWarning, "backup_failed", kindVolume, "The last backup failed"},
		{
			"VolumeBackupOverdue",
			severityWarning,
			"backup_overdue",
			kindVolume,
			"The last two days brought no daily backup",
		},
		{"BucketNotReady", severityWarning, "bucket_not_ready", kindBucket, "The cluster could not set up the bucket"},
	}
	rules := make([]rule, 0, len(problems)+3)
	rules = append(rules,
		rule{name: "VolumeBackupsOff", severity: severityWarning, reported: true, eval: e.volumesWithoutBackups},
		rule{name: "VolumePoolNearFull", severity: severityCritical, reported: true, eval: e.volumePoolsNearFull},
		rule{name: "VolumePoolOverpromised", severity: severityWarning, reported: true, eval: volumePoolsOverpromised},
	)
	for _, p := range problems {
		rules = append(rules, rule{name: p.name, severity: p.severity, reported: true,
			eval: func(ctx context.Context, ev evaluation) ([]sample, error) {
				rows, err := e.queries.CountStorageProblems(ctx, p.problem)
				if err != nil {
					return nil, fmt.Errorf("count storage problems: %w", err)
				}
				var samples []sample
				for _, row := range rows {
					id := row.ClusterID.String()
					if ev.clusters.silent(id) {
						continue
					}
					samples = append(samples, sample{
						labels:  map[string]string{labelCluster: id},
						value:   float64(row.Problems),
						summary: storageSummary(p.cause, p.kind, ev.clusters.name(id), row),
					})
				}
				return samples, nil
			}})
	}
	return rules
}

// storageSummary is one line with the cause, how many volumes or buckets have it, and the names of up to two.
func storageSummary(cause, kind, cluster string, row genDb.CountStorageProblemsRow) string {
	names := strings.Join(row.Examples, " and ")
	lead := ": "
	if row.Problems > int64(len(row.Examples)) {
		lead = ", such as "
	}
	return fmt.Sprintf("%s for %s in cluster %s%s%s", cause, counted(row.Problems, kind), cluster, lead, names)
}

func counted(n int64, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func (e *Evaluator) volumesWithoutBackups(ctx context.Context, ev evaluation) ([]sample, error) {
	rows, err := e.queries.CountVolumesWithoutBackups(ctx)
	if err != nil {
		return nil, fmt.Errorf("count volumes without backups: %w", err)
	}
	var samples []sample
	for _, row := range rows {
		id := row.ClusterID.String()
		if ev.clusters.silent(id) {
			continue
		}
		samples = append(samples, sample{
			labels: map[string]string{labelCluster: id},
			value:  float64(row.Volumes),
			summary: fmt.Sprintf("Cluster %s holds %s and makes no backups",
				ev.clusters.name(id), counted(row.Volumes, kindVolume)),
		})
	}
	return samples, nil
}

func (e *Evaluator) volumePoolsNearFull(_ context.Context, ev evaluation) ([]sample, error) {
	return volumePools(ev, func(pool capacity.VolumePool) *sample {
		used := float64(pool.Used) / float64(pool.Size)
		if used < share(e.cfg.VolumePoolPercent) {
			return nil
		}
		return &sample{value: used, summary: fmt.Sprintf("is %.0f%% full", used*percent)}
	})
}

// volumePoolsOverpromised holds for each pool whose volumes may grow past what it holds outside its reserve.
func volumePoolsOverpromised(_ context.Context, ev evaluation) ([]sample, error) {
	return volumePools(ev, func(pool capacity.VolumePool) *sample {
		holds := pool.Size - pool.Reserve
		if pool.Promised <= holds {
			return nil
		}
		return &sample{
			value: float64(pool.Promised) / float64(pool.Size),
			summary: fmt.Sprintf("has volumes of %d GiB and holds %d GiB for them",
				pool.Promised/bytesPerGiB, max(holds, 0)/bytesPerGiB),
		}
	})
}

// volumePools returns the sample check finds for each server's pool, with the pool's labels and name. A pool of
// size 0 has not been made.
func volumePools(ev evaluation, check func(capacity.VolumePool) *sample) ([]sample, error) {
	var samples []sample
	for _, row := range ev.clusters.rows {
		if row.RemovedAt != nil || row.SilentSince != nil || len(row.VolumePools) == 0 {
			continue
		}
		var pools []capacity.VolumePool
		if err := json.Unmarshal(row.VolumePools, &pools); err != nil {
			return nil, fmt.Errorf("decode volume pools of cluster %s: %w", row.ID, err)
		}
		for _, pool := range pools {
			if pool.Size == 0 {
				continue
			}
			found := check(pool)
			if found == nil {
				continue
			}
			found.labels = map[string]string{
				labelCluster: row.ID.String(), labelServer: pool.Server, labelPool: pool.Name,
			}
			found.summary = fmt.Sprintf("Volume pool %s on server %s in cluster %s %s",
				pool.Name, pool.Server, ev.clusters.name(row.ID.String()), found.summary)
			samples = append(samples, *found)
		}
	}
	return samples, nil
}

// objectStoresDown holds for each object store without a ready pod, or that reports it can store nothing.
func (e *Evaluator) objectStoresDown(ctx context.Context, ev evaluation) ([]sample, error) {
	return e.objectStores(ctx, ev, func(store chClient.ObjectStore, cluster string) *sample {
		if !store.Down() {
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
func (e *Evaluator) objectStoresDegraded(ctx context.Context, ev evaluation) ([]sample, error) {
	return e.objectStores(ctx, ev, func(store chClient.ObjectStore, cluster string) *sample {
		missing := store.ReadyPods < store.DesiredPods || store.OfflineDisks > 0
		if store.Down() || !missing {
			return nil
		}
		return &sample{
			value: float64(store.OfflineDisks),
			summary: fmt.Sprintf("The object store of cluster %s has %d of its %d pods ready and %s offline",
				cluster, store.ReadyPods, store.DesiredPods, counted(store.OfflineDisks, "disk")),
		}
	})
}

func (e *Evaluator) objectStoresNearFull(ctx context.Context, ev evaluation) ([]sample, error) {
	return e.objectStores(ctx, ev, func(store chClient.ObjectStore, cluster string) *sample {
		if store.SizeBytes == 0 {
			return nil
		}
		used := float64(store.UsedBytes) / float64(store.SizeBytes)
		if used < share(e.cfg.ObjectStorePercent) {
			return nil
		}
		return &sample{
			value:   used,
			summary: fmt.Sprintf("The object store of cluster %s is %.0f%% full", cluster, used*percent),
		}
	})
}

// objectStores returns the sample check finds for each cluster's object store, with the cluster as its label.
func (e *Evaluator) objectStores(
	ctx context.Context,
	ev evaluation,
	check func(store chClient.ObjectStore, cluster string) *sample,
) ([]sample, error) {
	stores, err := e.clickhouse.ObjectStores(ctx, ev.now.Add(-storeWindow))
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

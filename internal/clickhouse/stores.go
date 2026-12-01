package clickhouse

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const (
	logsTable      = "otel_logs"
	gaugeTable     = "otel_metrics_gauge"
	histogramTable = "otel_metrics_histogram"
)

// TelemetryTables is every table the migrations create that holds tenant telemetry; each sorts by WorkspaceId first.
var TelemetryTables = []string{
	logsTable,
	"otel_traces",
	"otel_traces_trace_id_ts",
	gaugeTable,
	"otel_metrics_sum",
	histogramTable,
	"otel_metrics_exponential_histogram",
	"otel_metrics_summary",
}

// Disk is one of the server's disks.
type Disk struct {
	Name      string
	UsedBytes uint64
	FreeBytes uint64
}

// Health is the state of the server the client reached, for the tables in the client's database.
type Health struct {
	Disks       []Disk
	ActiveParts uint64
	// MaxPartitionParts is the most active parts any one partition of a table holds.
	MaxPartitionParts uint64
	RunningMerges     uint64
	// ReplicatedTables counts the replicated tables; the replication fields are zero without one.
	ReplicatedTables uint64
	ReplicationQueue uint64
	MaxReplicaDelay  time.Duration
	FailedQueries    uint64
	FailedInserts    uint64
	StartedAt        time.Time
}

// healthQuery reads every Health field in one query, so one server answers them all.
const healthQuery = `SELECT
 (SELECT groupArray(name) FROM system.disks),
 (SELECT groupArray(total_space - free_space) FROM system.disks),
 (SELECT groupArray(free_space) FROM system.disks),
 (SELECT count() FROM system.parts WHERE active AND database = currentDatabase()),
 (SELECT max(parts) FROM (SELECT count() AS parts FROM system.parts WHERE active AND database = currentDatabase()
  GROUP BY table, partition_id)),
 (SELECT count() FROM system.merges WHERE database = currentDatabase()),
 (SELECT count() FROM system.replicas WHERE database = currentDatabase()),
 (SELECT count() FROM system.replication_queue WHERE database = currentDatabase()),
 (SELECT max(absolute_delay) FROM system.replicas WHERE database = currentDatabase()),
 (SELECT sumIf(value, event = 'FailedQuery') FROM system.events),
 (SELECT sumIf(value, event = 'FailedInsertQuery') FROM system.events),
 now() - uptime()`

// Health reads the disks, parts, merges, replication and failure counts of the server the client reaches.
func (c *Client) Health(ctx context.Context) (Health, error) {
	var (
		health Health
		names  []string
		used   []uint64
		free   []uint64
		delay  uint64
	)
	err := c.scanRow(ctx, "StoreHealth", healthQuery, nil,
		&names, &used, &free, &health.ActiveParts, &health.MaxPartitionParts, &health.RunningMerges,
		&health.ReplicatedTables, &health.ReplicationQueue, &delay, &health.FailedQueries, &health.FailedInserts,
		&health.StartedAt)
	if err != nil {
		return Health{}, fmt.Errorf("read clickhouse health: %w", err)
	}
	for i, name := range names {
		health.Disks = append(health.Disks, Disk{Name: name, UsedBytes: used[i], FreeBytes: free[i]})
	}
	health.MaxReplicaDelay = time.Duration(delay) * time.Second
	return health, nil
}

// WorkspaceStorage estimates the bytes each workspace's telemetry takes on disk from the primary index alone: each
// granule counts toward the workspace its first row belongs to, at its part's average bytes per row.
func (c *Client) WorkspaceStorage(ctx context.Context) (map[string]float64, error) {
	granules := make([]string, len(TelemetryTables))
	for i, table := range TelemetryTables {
		granules[i] = fmt.Sprintf(
			"SELECT '%[1]s' AS table, part_name, WorkspaceId, rows_in_granule FROM mergeTreeIndex(currentDatabase(), '%[1]s')",
			table,
		)
	}
	rows, err := c.query(ctx, "WorkspaceStorage", `SELECT WorkspaceId, sum(g.rows_in_granule * p.bytes_per_row)
 FROM (`+strings.Join(granules, " UNION ALL ")+`) AS g
 INNER JOIN (SELECT table, name, bytes_on_disk / rows AS bytes_per_row FROM system.parts
  WHERE active AND database = currentDatabase() AND rows > 0) AS p
 ON g.table = p.table AND g.part_name = p.name
 GROUP BY WorkspaceId`)
	if err != nil {
		return nil, fmt.Errorf("query workspace storage: %w", err)
	}
	defer rows.Close()
	storage := map[string]float64{}
	for rows.Next() {
		var (
			workspace string
			bytes     float64
		)
		if err = rows.Scan(&workspace, &bytes); err != nil {
			return nil, fmt.Errorf("scan workspace storage: %w", err)
		}
		storage[workspace] = bytes
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate workspace storage: %w", err)
	}
	return storage, nil
}

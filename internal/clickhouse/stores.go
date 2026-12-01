package clickhouse

import (
	"context"
	"fmt"
	"time"
)

// Disk is one of the server's disks.
type Disk struct {
	Name      string
	UsedBytes uint64
	FreeBytes uint64
}

// Health is the state of the server the client reached: its disks and failed inserts across the server, and the
// parts and merges of the tables in the client's database.
type Health struct {
	Disks       []Disk
	ActiveParts uint64
	// MaxPartitionParts is the most active parts any one partition of a table holds.
	MaxPartitionParts uint64
	RunningMerges     uint64
	FailedInserts     uint64
	StartedAt         time.Time
}

// healthQuery reads every Health field in one query, from one server.
const healthQuery = `SELECT
 (SELECT groupArray(name) FROM system.disks),
 (SELECT groupArray(total_space - free_space) FROM system.disks),
 (SELECT groupArray(free_space) FROM system.disks),
 (SELECT count() FROM system.parts WHERE active AND database = currentDatabase()),
 (SELECT max(parts) FROM (SELECT count() AS parts FROM system.parts WHERE active AND database = currentDatabase()
  GROUP BY table, partition_id)),
 (SELECT count() FROM system.merges WHERE database = currentDatabase()),
 (SELECT sumIf(value, event = 'FailedInsertQuery') FROM system.events),
 now() - uptime()`

// Health reads the disks, parts, merges and failed inserts of the server the client reaches.
func (c *Client) Health(ctx context.Context) (Health, error) {
	ctx, cancel := context.WithTimeout(ctx, c.queryTimeout)
	defer cancel()
	var (
		health Health
		names  []string
		used   []uint64
		free   []uint64
	)
	query := healthQuery + fmt.Sprintf(" SETTINGS max_execution_time = %d", int(c.queryTimeout.Seconds()))
	err := c.scanRow(ctx, "StoreHealth", query, nil,
		&names, &used, &free, &health.ActiveParts, &health.MaxPartitionParts, &health.RunningMerges,
		&health.FailedInserts, &health.StartedAt)
	if err != nil {
		return Health{}, fmt.Errorf("read clickhouse health: %w", err)
	}
	for i, name := range names {
		health.Disks = append(health.Disks, Disk{Name: name, UsedBytes: used[i], FreeBytes: free[i]})
	}
	return health, nil
}

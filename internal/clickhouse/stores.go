package clickhouse

import (
	"context"
	"fmt"
	"time"
)

// Disk is one of the server's local disks.
type Disk struct {
	Name      string
	UsedBytes uint64
	FreeBytes uint64
}

// Health is the server's local disks and failed inserts, and the parts and merges of the client's database.
type Health struct {
	Disks       []Disk
	ActiveParts uint64
	// MaxPartitionParts is the most active parts any one partition of a table holds.
	MaxPartitionParts uint64
	RunningMerges     uint64
	// FailedInserts counts since the server started.
	FailedInserts uint64
}

// healthQuery reads every Health field in one query, from one server.
const healthQuery = `SELECT
 (SELECT groupArray((name, toUInt64(total_space - free_space), free_space)) FROM system.disks WHERE NOT is_remote),
 (SELECT count() FROM system.parts WHERE active AND database = currentDatabase()),
 (SELECT max(parts) FROM (SELECT count() AS parts FROM system.parts WHERE active AND database = currentDatabase()
  GROUP BY table, partition_id)),
 (SELECT count() FROM system.merges WHERE database = currentDatabase()),
 (SELECT sumIf(value, event = 'FailedInsertQuery') FROM system.events)`

// Health reads the disks, parts, merges and failed inserts of the server the client reaches.
func (c *Client) Health(ctx context.Context) (Health, error) {
	ctx, cancel := context.WithTimeout(ctx, c.queryTimeout)
	defer cancel()
	var (
		health Health
		disks  [][]any
	)
	query := healthQuery + fmt.Sprintf(" SETTINGS max_execution_time = %d", int(c.queryTimeout.Seconds()))
	err := c.scanRow(ctx, "StoreHealth", query, nil,
		&disks, &health.ActiveParts, &health.MaxPartitionParts, &health.RunningMerges,
		&health.FailedInserts)
	if err != nil {
		return Health{}, fmt.Errorf("read clickhouse health: %w", err)
	}
	for _, disk := range disks {
		name, nameOK := disk[0].(string)
		used, usedOK := disk[1].(uint64)
		free, freeOK := disk[2].(uint64)
		if typed := nameOK && usedOK && freeOK; !typed {
			return Health{}, fmt.Errorf("read clickhouse disk %v: unexpected column types", disk)
		}
		health.Disks = append(health.Disks, Disk{Name: name, UsedBytes: used, FreeBytes: free})
	}
	return health, nil
}

// FailedInserts counts the inserts into any database that failed on the server from since on, from
// system.metric_log.
func (c *Client) FailedInserts(ctx context.Context, since time.Time) (uint64, error) {
	var failed uint64
	err := c.scanRow(ctx, "FailedInserts",
		"SELECT sum(ProfileEvent_FailedInsertQuery) FROM system.metric_log WHERE event_time >= ? "+
			fmt.Sprintf("SETTINGS max_execution_time = %d", c.timeoutSeconds()),
		[]any{since}, &failed)
	if err != nil {
		return 0, fmt.Errorf("read clickhouse failed inserts: %w", err)
	}
	return failed, nil
}

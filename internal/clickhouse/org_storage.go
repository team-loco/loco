package clickhouse

import (
	"context"
	"fmt"
)

// OrgStorage is the disk an organization's telemetry takes, estimated per signal.
type OrgStorage struct {
	// OrganizationID is empty for telemetry no organization owns: Loco's own and its clusters'.
	OrganizationID string
	Logs           int64
	Metrics        int64
	Traces         int64
}

// orgStorageQuery splits each signal's disk across organizations by the uncompressed bytes each wrote.
const orgStorageQuery = `WITH
 disk AS (SELECT multiIf(startsWith(table, 'otel_logs'), 'logs', startsWith(table, 'otel_traces'), 'traces',
   'metrics') AS Signal, sum(bytes_on_disk) AS Disk
  FROM system.parts WHERE active AND database = currentDatabase() AND startsWith(table, 'otel_')
   AND table != 'otel_storage' GROUP BY Signal),
 usage AS (SELECT OrganizationId, Signal, sum(Bytes) AS Bytes FROM otel_storage GROUP BY OrganizationId, Signal),
 share AS (SELECT OrganizationId, Signal, toInt64(Bytes / sum(Bytes) OVER (PARTITION BY Signal) * Disk) AS Estimate
  FROM usage INNER JOIN disk USING Signal)
SELECT OrganizationId, sumIf(Estimate, Signal = 'logs'), sumIf(Estimate, Signal = 'metrics'),
 sumIf(Estimate, Signal = 'traces'), (SELECT toInt64(sum(Disk)) FROM disk)
FROM share
GROUP BY OrganizationId
ORDER BY sum(Estimate) DESC, OrganizationId
LIMIT ?`

// OrgStorage returns the limit organizations with the most telemetry on disk, largest first, and all telemetry's disk.
func (c *Client) OrgStorage(ctx context.Context, limit int) ([]OrgStorage, int64, error) {
	ctx, cancel := context.WithTimeout(ctx, c.queryTimeout)
	defer cancel()
	query := orgStorageQuery + fmt.Sprintf(" SETTINGS max_execution_time = %d", int(c.queryTimeout.Seconds()))
	rows, err := c.query(ctx, "OrgStorage", query, limit)
	if err != nil {
		return nil, 0, fmt.Errorf("query organization storage: %w", err)
	}
	defer rows.Close()
	var (
		orgs  []OrgStorage
		total int64
	)
	for rows.Next() {
		var org OrgStorage
		if err = rows.Scan(&org.OrganizationID, &org.Logs, &org.Metrics, &org.Traces, &total); err != nil {
			return nil, 0, fmt.Errorf("scan organization storage: %w", err)
		}
		orgs = append(orgs, org)
	}
	if err = rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate organization storage: %w", err)
	}
	return orgs, total, nil
}

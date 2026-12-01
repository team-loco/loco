package clickhouse

import (
	"context"
	"fmt"

	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
)

// orgStorageQuery splits each table's disk by the bytes each organization wrote, less the uncounted rows' share.
const orgStorageQuery = `WITH
 disk AS (SELECT if(table = 'otel_traces_trace_id_ts', 'otel_traces', table) AS Table, sum(bytes_on_disk) AS Disk,
   sumIf(rows, table != 'otel_traces_trace_id_ts') AS PartRows
  FROM system.parts WHERE active AND database = currentDatabase() GROUP BY Table),
 usage AS (SELECT OrganizationId, Table, sum(Bytes) AS Bytes, sum(Rows) AS Rows FROM otel_storage
  GROUP BY OrganizationId, Table),
 split AS (SELECT Table, Disk, toInt64(Disk * least(1, sum(Rows) / any(PartRows))) AS Attributed, sum(Bytes) AS Bytes
  FROM usage INNER JOIN disk USING Table GROUP BY Table, Disk),
 share AS (SELECT OrganizationId, usage.Table AS Table, toInt64(usage.Bytes / split.Bytes * Attributed) AS Estimate
  FROM usage INNER JOIN split USING Table)
SELECT * FROM ((SELECT false, OrganizationId, sumIf(Estimate, Table = 'otel_logs'),
  sumIf(Estimate, startsWith(Table, 'otel_metrics_')), sumIf(Estimate, Table = 'otel_traces'), 0
 FROM share GROUP BY OrganizationId ORDER BY sum(Estimate) DESC, OrganizationId LIMIT ?)
UNION ALL
(SELECT true, '', sumIf(Disk - Attributed, Table = 'otel_logs'),
  sumIf(Disk - Attributed, startsWith(Table, 'otel_metrics_')), sumIf(Disk - Attributed, Table = 'otel_traces'),
  toInt64(sum(Disk))
 FROM split))`

// OrgStorage returns the limit organizations with the most telemetry on disk, the unattributed disk and the total.
func (c *Client) OrgStorage(ctx context.Context, limit int) (*clusterv1.ListOrgTelemetryStorageResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, c.queryTimeout)
	defer cancel()
	query := orgStorageQuery + fmt.Sprintf(" SETTINGS max_execution_time = %d", int(c.queryTimeout.Seconds()))
	rows, err := c.query(ctx, "OrgStorage", query, limit)
	if err != nil {
		return nil, fmt.Errorf("query organization storage: %w", err)
	}
	defer rows.Close()
	response := &clusterv1.ListOrgTelemetryStorageResponse{}
	for rows.Next() {
		var (
			unattributed bool
			total        int64
		)
		org := &clusterv1.OrgTelemetryStorage{}
		err = rows.Scan(&unattributed, &org.OrgId, &org.LogBytes, &org.MetricBytes, &org.TraceBytes, &total)
		if err != nil {
			return nil, fmt.Errorf("scan organization storage: %w", err)
		}
		if unattributed {
			response.Unattributed, response.TotalBytes = org, total
			continue
		}
		response.Orgs = append(response.Orgs, org)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate organization storage: %w", err)
	}
	return response, nil
}

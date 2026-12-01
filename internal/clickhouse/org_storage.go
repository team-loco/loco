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
 share AS (SELECT OrganizationId, Table,
   any(Disk) * least(1, sum(sum(Rows)) OVER tables / any(PartRows)) AS Attributed,
   toInt64(sum(Bytes) / sum(sum(Bytes)) OVER tables * Attributed) AS Estimate
  FROM otel_storage INNER JOIN disk USING Table
  GROUP BY OrganizationId, Table WINDOW tables AS (PARTITION BY Table))
SELECT OrganizationId, sumIf(Estimate, Table = 'otel_logs'), sumIf(Estimate, startsWith(Table, 'otel_metrics_')),
 sumIf(Estimate, Table = 'otel_traces'),
 (SELECT toInt64(sumIf(Disk, Table = 'otel_logs')) FROM disk),
 (SELECT toInt64(sumIf(Disk, startsWith(Table, 'otel_metrics_'))) FROM disk),
 (SELECT toInt64(sumIf(Disk, Table = 'otel_traces')) FROM disk)
FROM share
GROUP BY OrganizationId WITH TOTALS
ORDER BY sum(Estimate) DESC, OrganizationId
LIMIT ?`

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
	var logs, metrics, traces int64
	for rows.Next() {
		org := &clusterv1.OrgTelemetryStorage{}
		err = rows.Scan(&org.OrgId, &org.LogBytes, &org.MetricBytes, &org.TraceBytes, &logs, &metrics, &traces)
		if err != nil {
			return nil, fmt.Errorf("scan organization storage: %w", err)
		}
		response.Orgs = append(response.Orgs, org)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate organization storage: %w", err)
	}
	counted := &clusterv1.OrgTelemetryStorage{}
	if err = rows.Totals(&counted.OrgId, &counted.LogBytes, &counted.MetricBytes, &counted.TraceBytes,
		&logs, &metrics, &traces); err != nil {
		return nil, fmt.Errorf("read organization storage totals: %w", err)
	}
	response.TotalBytes = logs + metrics + traces
	response.Unattributed = &clusterv1.OrgTelemetryStorage{
		LogBytes:    logs - counted.GetLogBytes(),
		MetricBytes: metrics - counted.GetMetricBytes(),
		TraceBytes:  traces - counted.GetTraceBytes(),
	}
	return response, nil
}

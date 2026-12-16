package clickhouse

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/team-loco/loco/internal/systemtenant"
)

// BucketUsage returns the latest stored bytes each worker object store reported in [start, end], by
// bucket name. A bucket no store reported in that span is absent.
func (c *Client) BucketUsage(ctx context.Context, start, end time.Time) (map[string]int64, error) {
	ctx, cancel := c.queryContext(ctx)
	defer cancel()
	b := &positionalBinder{}
	filters := append(
		[]string{workspaceColumn + " = " + b.str(systemtenant.WorkspaceID)},
		metricSamples(BucketUsageMetrics[0], start, end, b)...,
	)
	query := fmt.Sprintf(
		"SELECT %s AS Bucket, toInt64(argMax(Value, TimeUnix)) FROM otel_metrics_gauge WHERE %s "+
			"GROUP BY Bucket SETTINGS max_execution_time = %d",
		bucketColumn, strings.Join(filters, " AND "), int(c.queryTimeout.Seconds()),
	)
	rows, err := c.query(ctx, "BucketUsage", query, b.args...)
	if err != nil {
		return nil, fmt.Errorf("query bucket usage: %w", err)
	}
	defer rows.Close()
	usage := map[string]int64{}
	for rows.Next() {
		var bucket string
		var bytes int64
		if err = rows.Scan(&bucket, &bytes); err != nil {
			return nil, fmt.Errorf("scan bucket usage: %w", err)
		}
		usage[bucket] = bytes
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate bucket usage: %w", err)
	}
	return usage, nil
}

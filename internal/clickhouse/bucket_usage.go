package clickhouse

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/team-loco/loco/internal/bucketmetrics"
	"github.com/team-loco/loco/internal/systemtenant"
)

// bucketUsageQuery reads each bucket's latest size in a time range from bucket_usage, whose sort key starts
// with the time, so it reads only the range's granules however long the day's history is.
const bucketUsageQuery = `SELECT Bucket, toInt64(argMax(Value, TimeUnix)) FROM bucket_usage
WHERE TimeUnix >= fromUnixTimestamp64Nano(?) AND TimeUnix <= fromUnixTimestamp64Nano(?)
GROUP BY Bucket SETTINGS max_execution_time = %d`

// BucketUsage returns the latest stored bytes each worker object store reported in [start, end], by
// bucket name. A bucket no store reported in that span is absent.
func (c *Client) BucketUsage(ctx context.Context, start, end time.Time) (map[string]int64, error) {
	ctx, cancel := c.queryContext(ctx)
	defer cancel()
	query := fmt.Sprintf(bucketUsageQuery, int(c.queryTimeout.Seconds()))
	rows, err := c.query(ctx, "BucketUsage", query, start.UnixNano(), end.UnixNano())
	if err != nil {
		return nil, fmt.Errorf("query bucket usage: %w", err)
	}
	return scanBucketUsage(rows)
}

// scanBucketUsage reads rows of a bucket name and its stored bytes, and closes them.
func scanBucketUsage(rows driver.Rows) (map[string]int64, error) {
	defer rows.Close()
	usage := map[string]int64{}
	for rows.Next() {
		var bucket string
		var bytes int64
		if err := rows.Scan(&bucket, &bytes); err != nil {
			return nil, fmt.Errorf("scan bucket usage: %w", err)
		}
		usage[bucket] = bytes
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate bucket usage: %w", err)
	}
	return usage, nil
}

// LastBucketUsage returns, for each of names, the last stored bytes its object store reported since start, from
// the usage gauge's full history. A bucket with no report since start is absent.
func (c *Client) LastBucketUsage(ctx context.Context, names []string, start time.Time) (map[string]int64, error) {
	ctx, cancel := c.queryContext(ctx)
	defer cancel()
	b := &positionalBinder{}
	filters := append(
		[]string{workspaceColumn + " = " + b.str(systemtenant.WorkspaceID)},
		metricSamples(bucketmetrics.UsageBytes, start, time.Now(), b)...,
	)
	filters = append(filters, columnIn(bucketColumn, names, b))
	query := fmt.Sprintf(
		"SELECT %s AS Bucket, toInt64(argMax(Value, TimeUnix)) FROM otel_metrics_gauge WHERE %s "+
			"GROUP BY Bucket SETTINGS max_execution_time = %d",
		bucketColumn, strings.Join(filters, " AND "), int(c.queryTimeout.Seconds()),
	)
	rows, err := c.query(ctx, "LastBucketUsage", query, b.args...)
	if err != nil {
		return nil, fmt.Errorf("query last bucket usage: %w", err)
	}
	return scanBucketUsage(rows)
}

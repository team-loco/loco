package clickhouse

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The gauges a worker reports for each volume a service or job mounts.
const (
	volumeCapacityMetric  = "k8s.volume.capacity"
	volumeAvailableMetric = "k8s.volume.available"
)

// recentVolumeUsage covers several collections of a mounted volume.
const recentVolumeUsage = 15 * time.Minute

// VolumeUsage is how full a volume was at MeasuredAt.
type VolumeUsage struct {
	ResourceID    string
	UsedBytes     int64
	CapacityBytes int64
	MeasuredAt    time.Time
}

// LastVolumeUsage returns the last usage measured since start of each volume among resourceIDs. A
// volume with no measurement since start is absent.
func (c *Client) LastVolumeUsage(
	ctx context.Context, workspaceID, environmentID string, resourceIDs []string, start time.Time,
) ([]VolumeUsage, error) {
	ctx, cancel := c.queryContext(ctx)
	defer cancel()
	now := time.Now()
	usage, err := c.volumeUsage(ctx, workspaceID, environmentID, resourceIDs, now.Add(-recentVolumeUsage), now)
	if err != nil {
		return nil, err
	}
	// Only a volume nothing mounts needs its whole history read.
	missing := slices.DeleteFunc(slices.Clone(resourceIDs), func(id string) bool {
		return slices.ContainsFunc(usage, func(volume VolumeUsage) bool { return volume.ResourceID == id })
	})
	if len(missing) == 0 {
		return usage, nil
	}
	older, err := c.volumeUsage(ctx, workspaceID, environmentID, missing, start, now)
	if err != nil {
		return nil, err
	}
	return append(usage, older...), nil
}

func (c *Client) volumeUsage(
	ctx context.Context, workspaceID, environmentID string, resourceIDs []string, start, end time.Time,
) ([]VolumeUsage, error) {
	b := &positionalBinder{}
	filters := append([]string{
		workspaceColumn + " = " + b.str(workspaceID),
		environmentColumn + " = " + b.str(environmentID),
		columnIn(resourceColumn, resourceIDs, b),
		columnIn("MetricName", []string{volumeCapacityMetric, volumeAvailableMetric}, b),
	}, metricTimeRange(start, end, b)...)
	query := fmt.Sprintf(`SELECT %[1]s AS Volume,
       toInt64(argMaxIf(Value, TimeUnix, MetricName = '%[2]s') -
               argMaxIf(Value, TimeUnix, MetricName = '%[3]s')),
       toInt64(argMaxIf(Value, TimeUnix, MetricName = '%[2]s')),
       maxIf(TimeUnix, MetricName = '%[3]s')
FROM otel_metrics_gauge WHERE %[4]s
GROUP BY Volume HAVING uniqExact(MetricName) = 2
SETTINGS max_execution_time = %[5]d`,
		resourceColumn, volumeCapacityMetric, volumeAvailableMetric, strings.Join(filters, " AND "),
		int(c.queryTimeout.Seconds()),
	)
	rows, err := c.query(ctx, "LastVolumeUsage", query, b.args...)
	if err != nil {
		return nil, fmt.Errorf("query volume usage: %w", err)
	}
	defer rows.Close()
	var usage []VolumeUsage
	for rows.Next() {
		var volume VolumeUsage
		if err = rows.Scan(
			&volume.ResourceID, &volume.UsedBytes, &volume.CapacityBytes, &volume.MeasuredAt,
		); err != nil {
			return nil, fmt.Errorf("scan volume usage: %w", err)
		}
		usage = append(usage, volume)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate volume usage: %w", err)
	}
	return usage, nil
}

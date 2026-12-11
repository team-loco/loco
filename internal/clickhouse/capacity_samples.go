package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	chdriver "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/ext"
	"github.com/ClickHouse/clickhouse-go/v2/lib/column"
	"github.com/team-loco/loco/internal/capacitymetrics"
)

//nolint:usestdlibvars // This is a ClickHouse SQL type, not a Go constant kind.
const capacityStringType column.Type = "String"

func capacityCohorts(ctx context.Context, samples []CapacitySample) (context.Context, error) {
	table, err := ext.NewTable(
		"capacity_cohorts",
		ext.Column("Cluster", capacityStringType),
		ext.Column("Source", capacityStringType),
		ext.Column("Captured", "DateTime64(9)"),
	)
	if err != nil {
		return nil, err
	}
	for _, sample := range samples {
		if err = table.Append(sample.Cluster, sample.Source, sample.At); err != nil {
			return nil, err
		}
	}
	return chdriver.Context(ctx, chdriver.WithExternalTable(table)), nil
}

// The source enforces a unique timestamp within its process identity. Repeated
// OTLP delivery therefore repeats the same immutable pod/metric point.
const capacityCohortFilter = `WorkspaceId=? AND bitAnd(Flags,1)=0
AND ClusterId IN (SELECT Cluster FROM capacity_cohorts)
AND TimeUnix IN (SELECT Captured FROM capacity_cohorts)
AND (ClusterId,Attributes['source_id'],TimeUnix)
 IN (SELECT Cluster,Source,Captured FROM capacity_cohorts)`

// capacityDepth is how many of each cluster's newest collections a lookup checks for a complete one.
const capacityDepth = 8

// capacityCollection is one collection's manifest and the pods it holds.
type capacityCollection struct {
	CapacitySample
	expected          float64
	cpu, memory, pods uint64
}

// complete reports whether every pod the manifest counts has both request points.
func (c capacityCollection) complete() bool {
	return float64(c.cpu) == c.expected && float64(c.memory) == c.expected && float64(c.pods) == c.expected
}

// capacityCollectionQuery aggregates the capacity_points rows matching a WHERE clause into collections,
// newest first per cluster. A group without a manifest is not a collection.
func capacityCollectionQuery(where string) string {
	return `SELECT Cluster,Source,TimeUnix,
maxIf(Value,Metric='` + capacitymetrics.Pods + `'),anyIf(Interval,Metric='` + capacitymetrics.Pods + `'),
uniqExactIf(PodUid,Metric='` + capacitymetrics.CPU + `'),uniqExactIf(PodUid,Metric='` + capacitymetrics.Memory + `'),
uniqExactIf(PodUid,Metric!='` + capacitymetrics.Pods + `')
FROM capacity_points WHERE ` + where + `
GROUP BY Cluster,Source,TimeUnix HAVING countIf(Metric='` + capacitymetrics.Pods + `')>0
ORDER BY Cluster,TimeUnix DESC,Source`
}

// capacitySamples returns each cluster's newest complete collection among its capacityDepth newest.
func (c *Client) capacitySamples(ctx context.Context, clusters []string) ([]CapacitySample, error) {
	since := time.Now().Add(-CapacityLookback)
	// The key range narrows the scan to the candidates; the tuple match keeps each one's own source.
	query := `WITH latest AS (SELECT Cluster,Source,TimeUnix FROM capacity_points
 WHERE has(?,Cluster) AND Metric='` + capacitymetrics.Pods + `' AND TimeUnix>=?
 GROUP BY Cluster,Source,TimeUnix ORDER BY Cluster,TimeUnix DESC,Source LIMIT ? BY Cluster)
` + capacityCollectionQuery(`has(?,Cluster) AND TimeUnix>=?
AND (Cluster,TimeUnix) IN (SELECT Cluster,TimeUnix FROM latest)
AND (Cluster,Source,TimeUnix) IN (SELECT Cluster,Source,TimeUnix FROM latest)`)
	collections, err := c.capacityCollections(
		ctx, "CapacitySamples", query, clusters, since, capacityDepth, clusters, since,
	)
	if err != nil {
		return nil, err
	}
	out := make([]CapacitySample, 0, len(clusters))
	found := map[string]bool{}
	for _, collection := range collections {
		if found[collection.Cluster] || !collection.complete() {
			continue
		}
		found[collection.Cluster] = true
		out = append(out, collection.CapacitySample)
	}
	return out, nil
}

// capacityCollections runs a capacityCollectionQuery and validates each manifest.
func (c *Client) capacityCollections(
	ctx context.Context,
	summary, query string,
	args ...any,
) ([]capacityCollection, error) {
	rows, err := c.query(ctx, summary, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query capacity collections: %w", err)
	}
	defer rows.Close()
	out := []capacityCollection{}
	for rows.Next() {
		var collection capacityCollection
		var interval string
		if err = rows.Scan(
			&collection.Cluster,
			&collection.Source,
			&collection.At,
			&collection.expected,
			&interval,
			&collection.cpu,
			&collection.memory,
			&collection.pods,
		); err != nil {
			return nil, err
		}
		duration, parseErr := time.ParseDuration(interval)
		if parseErr != nil || duration <= 0 {
			return nil, fmt.Errorf("invalid capacity collection interval %q", interval)
		}
		if !validCapacityCount(collection.expected) {
			return nil, errors.New("invalid capacity manifest count")
		}
		collection.Interval = duration
		out = append(out, collection)
	}
	return out, rows.Err()
}

func validCapacityCount(count float64) bool {
	if math.IsNaN(count) || math.IsInf(count, 0) {
		return false
	}
	return count >= 0 && count == math.Trunc(count)
}

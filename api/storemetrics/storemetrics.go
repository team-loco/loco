// Package storemetrics samples the health of the API's data stores and exports it as platform metrics.
package storemetrics

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	genDb "github.com/team-loco/loco/api/gen/db"
	chClient "github.com/team-loco/loco/internal/clickhouse"
)

// Scope names the instrumentation scope of the store metrics.
const Scope = "github.com/team-loco/loco/api/storemetrics"

const diskAttribute = attribute.Key("clickhouse.disk")

// counterStart is the start every store counter reports.
var counterStart = time.Unix(0, 0)

// Exporter sends metrics at once.
type Exporter func(context.Context, []metricdata.Metrics) error

// Collector samples Postgres and, when the API has one, ClickHouse.
type Collector struct {
	queries    genDb.Querier
	clickhouse *chClient.Client
	export     Exporter
}

// New samples the stores behind queries and clickhouse, which may be nil, and exports through export.
func New(queries genDb.Querier, clickhouse *chClient.Client, export Exporter) *Collector {
	return &Collector{queries: queries, clickhouse: clickhouse, export: export}
}

// Run samples every store and exports the samples it took, even when another store fails.
func (c *Collector) Run(ctx context.Context) error {
	now := time.Now()
	var (
		metrics []metricdata.Metrics
		errs    []error
	)
	if stats, err := c.queries.GetDatabaseStats(ctx); err != nil {
		errs = append(errs, fmt.Errorf("read postgres stats: %w", err))
	} else {
		metrics = append(metrics, postgresMetrics(stats, now)...)
	}
	if c.clickhouse != nil {
		if health, err := c.clickhouse.Health(ctx); err != nil {
			errs = append(errs, err)
		} else {
			metrics = append(metrics, clickhouseMetrics(health, now)...)
		}
	}
	if len(metrics) > 0 {
		errs = append(errs, c.export(ctx, metrics))
	}
	return errors.Join(errs...)
}

func postgresMetrics(stats genDb.GetDatabaseStatsRow, now time.Time) []metricdata.Metrics {
	return []metricdata.Metrics{
		gauge("loco.postgres.database.size", "By", "Disk space the API's database takes.",
			point(now, stats.SizeBytes)),
		gauge("loco.postgres.connections", "{connection}", "Connections open to any database on the server.",
			point(now, stats.Connections)),
		gauge("loco.postgres.connections.limit", "{connection}",
			"Connections the database server accepts from clients without a reserved slot.",
			point(now, stats.ClientConnectionLimit)),
	}
}

func clickhouseMetrics(health chClient.Health, now time.Time) []metricdata.Metrics {
	used := make([]metricdata.DataPoint[int64], len(health.Disks))
	free := make([]metricdata.DataPoint[int64], len(health.Disks))
	for i, disk := range health.Disks {
		name := diskAttribute.String(disk.Name)
		used[i] = point(now, int64(disk.UsedBytes), name)
		free[i] = point(now, int64(disk.FreeBytes), name)
	}
	return []metricdata.Metrics{
		gauge("loco.clickhouse.disk.used", "By", "Bytes in use on each of ClickHouse's disks.", used...),
		gauge("loco.clickhouse.disk.free", "By", "Bytes free on each of ClickHouse's disks.", free...),
		gauge("loco.clickhouse.parts.active", "{part}", "Active parts of the tables in Loco's telemetry database.",
			point(now, int64(health.ActiveParts))),
		gauge("loco.clickhouse.parts.max_per_partition", "{part}",
			"Most active parts in any one partition of a table in Loco's telemetry database.",
			point(now, int64(health.MaxPartitionParts))),
		gauge("loco.clickhouse.merges.running", "{merge}", "Merges running in Loco's telemetry database.",
			point(now, int64(health.RunningMerges))),
		counter(
			"loco.clickhouse.inserts.failed",
			"{query}",
			"Inserts into any database that failed since ClickHouse started.",
			now,
			int64(health.FailedInserts),
		),
	}
}

func point(now time.Time, value int64, attributes ...attribute.KeyValue) metricdata.DataPoint[int64] {
	return metricdata.DataPoint[int64]{Attributes: attribute.NewSet(attributes...), Time: now, Value: value}
}

func gauge(name, unit, description string, points ...metricdata.DataPoint[int64]) metricdata.Metrics {
	return metricdata.Metrics{
		Name: name, Unit: unit, Description: description,
		Data: metricdata.Gauge[int64]{DataPoints: points},
	}
}

// counter is a cumulative count the store keeps from its own start, sent under one fixed start time; a restart shows
// as the count falling.
func counter(name, unit, description string, now time.Time, value int64) metricdata.Metrics {
	return metricdata.Metrics{
		Name: name, Unit: unit, Description: description,
		Data: metricdata.Sum[int64]{
			Temporality: metricdata.CumulativeTemporality,
			IsMonotonic: true,
			DataPoints:  []metricdata.DataPoint[int64]{{StartTime: counterStart, Time: now, Value: value}},
		},
	}
}

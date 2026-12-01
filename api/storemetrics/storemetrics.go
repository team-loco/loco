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
		gauge("loco.postgres.connections", "{connection}", "Client connections open to the database server.",
			point(now, stats.Connections)),
		gauge("loco.postgres.connections.max", "{connection}", "Connections the database server accepts.",
			point(now, stats.MaxConnections)),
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
	metrics := []metricdata.Metrics{
		gauge("loco.clickhouse.disk.used", "By", "Bytes in use on each of ClickHouse's disks.", used...),
		gauge("loco.clickhouse.disk.free", "By", "Bytes free on each of ClickHouse's disks.", free...),
		gauge("loco.clickhouse.parts.active", "{part}", "Active parts of the telemetry tables.",
			point(now, int64(health.ActiveParts))),
		gauge("loco.clickhouse.parts.max_per_partition", "{part}",
			"Most active parts in any one partition of a telemetry table.",
			point(now, int64(health.MaxPartitionParts))),
		gauge("loco.clickhouse.merges.running", "{merge}", "Merges running on the telemetry tables.",
			point(now, int64(health.RunningMerges))),
		counter("loco.clickhouse.queries.failed", "{query}", "Queries that failed since ClickHouse started.",
			health.StartedAt, now, int64(health.FailedQueries)),
		counter("loco.clickhouse.inserts.failed", "{query}", "Inserts that failed since ClickHouse started.",
			health.StartedAt, now, int64(health.FailedInserts)),
	}
	if health.ReplicatedTables > 0 {
		metrics = append(metrics,
			gauge("loco.clickhouse.replication.queue", "{task}",
				"Tasks waiting in the replication queues of the telemetry tables.",
				point(now, int64(health.ReplicationQueue))),
			gauge("loco.clickhouse.replication.delay", "s", "Largest delay of any telemetry table replica.",
				point(now, int64(health.MaxReplicaDelay.Seconds()))),
		)
	}
	return metrics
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

// counter is a cumulative count kept by the store since start.
func counter(name, unit, description string, start, now time.Time, value int64) metricdata.Metrics {
	return metricdata.Metrics{
		Name: name, Unit: unit, Description: description,
		Data: metricdata.Sum[int64]{
			Temporality: metricdata.CumulativeTemporality,
			IsMonotonic: true,
			DataPoints:  []metricdata.DataPoint[int64]{{StartTime: start, Time: now, Value: value}},
		},
	}
}

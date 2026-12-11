-- +goose NO TRANSACTION
-- +goose Up
-- The capacity collector's points, sorted so one collection is contiguous. The view copies only the system
-- workspace's points, so telemetry purges, which delete by tenant, never need to cover this table.
CREATE TABLE IF NOT EXISTS ${DATABASE}.capacity_points
(
    `Cluster` LowCardinality(String) CODEC(ZSTD(3)),
    `Metric` LowCardinality(String) CODEC(ZSTD(3)),
    `TimeUnix` DateTime64(9) CODEC(Delta, ZSTD(3)),
    `Source` LowCardinality(String) CODEC(ZSTD(3)),
    `PodUid` String CODEC(ZSTD(3)),
    `Value` Float64 CODEC(ZSTD(3)),
    `Interval` LowCardinality(String) CODEC(ZSTD(3)),
    `RetentionDays` UInt32 CODEC(ZSTD(3))
)
ENGINE = MergeTree
PARTITION BY toDate(TimeUnix)
ORDER BY (Cluster, Metric, TimeUnix, Source)
TTL toDateTime(least(toUnixTimestamp(TimeUnix) + RetentionDays * 86400, 4294967295))
SETTINGS index_granularity = 8192, ttl_only_drop_parts = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS ${DATABASE}.capacity_points_mv
TO ${DATABASE}.capacity_points
DEFINER = CURRENT_USER SQL SECURITY DEFINER
AS SELECT
    ClusterId AS Cluster,
    MetricName AS Metric,
    TimeUnix,
    Attributes['source_id'] AS Source,
    Attributes['pod_uid'] AS PodUid,
    Value,
    CollectionInterval AS Interval,
    RetentionDays
FROM ${DATABASE}.otel_metrics_gauge
WHERE WorkspaceId = '${SYSTEM_WORKSPACE_ID}'
    AND MetricName IN ('${CAPACITY_PODS}', '${CAPACITY_CPU}', '${CAPACITY_MEMORY}')
    AND bitAnd(Flags, 1) = 0;

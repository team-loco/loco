-- +goose NO TRANSACTION
-- +goose Up
-- Each bucket's stored bytes as its object store reported them, sorted by time so a read of the last minutes
-- skips the rest. The view copies the system workspace's usage gauge. Partitions span an hour and drop whole
-- two hours after their newest row, well past the 15-minute window a read covers.
CREATE TABLE IF NOT EXISTS ${DATABASE}.bucket_usage
(
    `TimeUnix` DateTime64(9) CODEC(Delta, ZSTD(3)),
    `Bucket` String CODEC(ZSTD(3)),
    `Value` Float64 CODEC(ZSTD(3))
)
ENGINE = MergeTree
PARTITION BY toStartOfHour(TimeUnix)
ORDER BY (TimeUnix, Bucket)
TTL toDateTime(TimeUnix) + INTERVAL 2 HOUR
SETTINGS index_granularity = 8192, ttl_only_drop_parts = 1;

CREATE MATERIALIZED VIEW IF NOT EXISTS ${DATABASE}.bucket_usage_mv
TO ${DATABASE}.bucket_usage
DEFINER = CURRENT_USER SQL SECURITY DEFINER
AS SELECT TimeUnix, Attributes['${BUCKET_ATTRIBUTE}'] AS Bucket, Value
FROM ${DATABASE}.otel_metrics_gauge
WHERE WorkspaceId = '${SYSTEM_WORKSPACE_ID}'
    AND MetricName = '${BUCKET_USAGE}'
    AND bitAnd(Flags, 1) = 0;

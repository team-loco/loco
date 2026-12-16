-- +goose NO TRANSACTION
-- +goose Up
-- Each bucket's stored bytes as its object store reported them, sorted by time so a read of the last minutes
-- skips the rest of the day. The view copies the system workspace's usage gauge; a row outlives any read's
-- window by a day, and the size of a deleted bucket expires with it.
CREATE TABLE IF NOT EXISTS ${DATABASE}.bucket_usage
(
    `TimeUnix` DateTime64(9) CODEC(Delta, ZSTD(3)),
    `Bucket` String CODEC(ZSTD(3)),
    `Value` Float64 CODEC(ZSTD(3))
)
ENGINE = MergeTree
PARTITION BY toDate(TimeUnix)
ORDER BY (TimeUnix, Bucket)
TTL toDateTime(TimeUnix) + INTERVAL 1 DAY
SETTINGS index_granularity = 8192, ttl_only_drop_parts = 1;

CREATE MATERIALIZED VIEW IF NOT EXISTS ${DATABASE}.bucket_usage_mv
TO ${DATABASE}.bucket_usage
DEFINER = CURRENT_USER SQL SECURITY DEFINER
AS SELECT TimeUnix, Attributes['${BUCKET_ATTRIBUTE}'] AS Bucket, Value
FROM ${DATABASE}.otel_metrics_gauge
WHERE WorkspaceId = '${SYSTEM_WORKSPACE_ID}'
    AND MetricName = '${BUCKET_USAGE}'
    AND bitAnd(Flags, 1) = 0;

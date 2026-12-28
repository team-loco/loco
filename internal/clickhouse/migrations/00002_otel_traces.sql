-- +goose NO TRANSACTION
-- +goose Up
-- Ingest stamps loco.retention.days from the organization's retention limits. least() caps the expiry
-- at the last DateTime, so a long retention cannot wrap around to an earlier one.
-- A resource runs in several environments; the key keeps each environment's spans together.
CREATE TABLE IF NOT EXISTS ${DATABASE}.otel_traces
(
    `Timestamp` DateTime64(9) CODEC(Delta(8), ZSTD(3)),
    `TraceId` String CODEC(ZSTD(3)),
    `SpanId` String CODEC(ZSTD(3)),
    `ParentSpanId` String CODEC(ZSTD(3)),
    `TraceState` String CODEC(ZSTD(3)),
    `SpanName` LowCardinality(String) CODEC(ZSTD(3)),
    `SpanKind` LowCardinality(String) CODEC(ZSTD(3)),
    `ServiceName` LowCardinality(String) CODEC(ZSTD(3)),
    `ResourceAttributes` Map(LowCardinality(String), String) CODEC(ZSTD(3)),
    `ScopeName` String CODEC(ZSTD(3)),
    `ScopeVersion` String CODEC(ZSTD(3)),
    `SpanAttributes` Map(LowCardinality(String), String) CODEC(ZSTD(3)),
    `Duration` UInt64 CODEC(ZSTD(3)),
    `StatusCode` LowCardinality(String) CODEC(ZSTD(3)),
    `StatusMessage` String CODEC(ZSTD(3)),
    `Events.Timestamp` Array(DateTime64(9)) CODEC(ZSTD(3)),
    `Events.Name` Array(LowCardinality(String)) CODEC(ZSTD(3)),
    `Events.Attributes` Array(Map(LowCardinality(String), String)) CODEC(ZSTD(3)),
    `Links.TraceId` Array(String) CODEC(ZSTD(3)),
    `Links.SpanId` Array(String) CODEC(ZSTD(3)),
    `Links.TraceState` Array(String) CODEC(ZSTD(3)),
    `Links.Attributes` Array(Map(LowCardinality(String), String)) CODEC(ZSTD(3)),
    `SampleRate` UInt64 MATERIALIZED greatest(toUInt64OrZero(SpanAttributes['SampleRate']), 1) CODEC(T64, ZSTD(3)),
    `OrganizationId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.organization.id'] CODEC(ZSTD(3)),
    `WorkspaceId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.workspace.id'] CODEC(ZSTD(3)),
    `EnvironmentId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.environment.id'] CODEC(ZSTD(3)),
    `ResourceId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.resource.id'] CODEC(ZSTD(3)),
    `RetentionDays` UInt32 MATERIALIZED toUInt32(ResourceAttributes['loco.retention.days']) CODEC(ZSTD(3)),
    -- The in-memory size of the columns GetTrace returns, which its query reads to bound a trace's size.
    `SpanBytes` UInt64 MATERIALIZED byteSize(Timestamp, TraceId, SpanId, ParentSpanId, SpanName, SpanKind, ServiceName, Duration,
        StatusCode, StatusMessage, WorkspaceId, EnvironmentId, ResourceId, ResourceAttributes, SpanAttributes, ScopeName, ScopeVersion,
        `Events.Timestamp`, `Events.Name`, `Events.Attributes`, `Links.TraceId`, `Links.SpanId`, `Links.Attributes`) CODEC(T64, ZSTD(3)),
    `ResourceAttributeItems` Array(String) ALIAS arrayMap((arr) -> concat(arr.1, '=', arr.2), ResourceAttributes::Array(Tuple(String, String))),
    `SpanAttributeItems` Array(String) ALIAS arrayMap((arr) -> concat(arr.1, '=', arr.2), SpanAttributes::Array(Tuple(String, String))),
    INDEX idx_organization_id OrganizationId TYPE text(tokenizer = 'array'),
    INDEX idx_trace_id TraceId TYPE text(tokenizer = 'array'),
    INDEX idx_link_trace_id `Links.TraceId` TYPE text(tokenizer = 'array'),
    INDEX idx_res_attr_key mapKeys(ResourceAttributes) TYPE text(tokenizer = 'array'),
    INDEX idx_res_attr_items ResourceAttributeItems TYPE text(tokenizer = 'array'),
    INDEX idx_span_attr_key mapKeys(SpanAttributes) TYPE text(tokenizer = 'array'),
    INDEX idx_span_attr_items SpanAttributeItems TYPE text(tokenizer = 'array'),
    INDEX idx_duration Duration TYPE minmax GRANULARITY 1,
    INDEX idx_lower_span_name SpanName TYPE text(tokenizer = 'splitByNonAlpha', preprocessor = lower(SpanName))
)
ENGINE = MergeTree
PARTITION BY toDate(Timestamp)
ORDER BY (WorkspaceId, EnvironmentId, ResourceId, toDateTime(Timestamp))
TTL toDateTime(least(toUnixTimestamp(Timestamp) + RetentionDays * 86400, 4294967295))
SETTINGS index_granularity = 8192, ttl_only_drop_parts = 0, enable_block_number_column = 1, enable_block_offset_column = 1;

CREATE TABLE IF NOT EXISTS ${DATABASE}.otel_traces_trace_id_ts
(
    `OrganizationId` LowCardinality(String) CODEC(ZSTD(3)),
    `WorkspaceId` LowCardinality(String) CODEC(ZSTD(3)),
    `EnvironmentId` LowCardinality(String) CODEC(ZSTD(3)),
    `ResourceId` LowCardinality(String) CODEC(ZSTD(3)),
    `TraceId` String CODEC(ZSTD(3)),
    `Start` DateTime CODEC(Delta, ZSTD(3)),
    `End` DateTime CODEC(Delta, ZSTD(3)),
    `RetentionDays` UInt32 CODEC(ZSTD(3)),
    INDEX idx_trace_id TraceId TYPE bloom_filter(0.01) GRANULARITY 1
)
ENGINE = MergeTree
PARTITION BY toDate(Start)
ORDER BY (WorkspaceId, TraceId, Start)
TTL toDateTime(least(toUnixTimestamp(End) + RetentionDays * 86400, 4294967295))
SETTINGS index_granularity = 8192, ttl_only_drop_parts = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS ${DATABASE}.otel_traces_trace_id_ts_mv
TO ${DATABASE}.otel_traces_trace_id_ts
DEFINER = CURRENT_USER SQL SECURITY DEFINER
AS SELECT
    OrganizationId,
    WorkspaceId,
    EnvironmentId,
    ResourceId,
    TraceId,
    min(Timestamp) AS Start,
    max(Timestamp) AS End,
    max(RetentionDays) AS RetentionDays
FROM ${DATABASE}.otel_traces
WHERE TraceId != ''
GROUP BY OrganizationId, WorkspaceId, EnvironmentId, ResourceId, TraceId;

CREATE MATERIALIZED VIEW IF NOT EXISTS ${DATABASE}.otel_traces_storage_mv
TO ${DATABASE}.otel_storage
DEFINER = CURRENT_USER SQL SECURITY DEFINER
AS SELECT toDate(Timestamp) AS Day, 'otel_traces' AS Table, OrganizationId, WorkspaceId, ResourceId, RetentionDays,
    count() AS Rows, sum(byteSize(*)) AS Bytes
FROM ${DATABASE}.otel_traces
GROUP BY Day, OrganizationId, WorkspaceId, ResourceId, RetentionDays;

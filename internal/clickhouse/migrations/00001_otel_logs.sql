-- +goose NO TRANSACTION
-- +goose Up
-- Ingest stamps loco.retention.days from the organization's retention limits. least() caps the expiry
-- at the last DateTime, so a long retention cannot wrap around to an earlier one.
CREATE TABLE IF NOT EXISTS ${DATABASE}.otel_logs
(
    `Timestamp` DateTime64(9) CODEC(Delta(8), ZSTD(3)),
    `TraceId` String CODEC(ZSTD(3)),
    `SpanId` String CODEC(ZSTD(3)),
    `TraceFlags` UInt8,
    `SeverityText` LowCardinality(String) CODEC(ZSTD(3)),
    `SeverityNumber` UInt8,
    `ServiceName` LowCardinality(String) CODEC(ZSTD(3)),
    `Body` String CODEC(ZSTD(3)),
    `ResourceSchemaUrl` LowCardinality(String) CODEC(ZSTD(3)),
    `ResourceAttributes` Map(LowCardinality(String), String) CODEC(ZSTD(3)),
    `ScopeSchemaUrl` LowCardinality(String) CODEC(ZSTD(3)),
    `ScopeName` String CODEC(ZSTD(3)),
    `ScopeVersion` LowCardinality(String) CODEC(ZSTD(3)),
    `ScopeAttributes` Map(LowCardinality(String), String) CODEC(ZSTD(3)),
    `LogAttributes` Map(LowCardinality(String), String) CODEC(ZSTD(3)),
    `EventName` String CODEC(ZSTD(3)),
    `OrganizationId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.organization.id'] CODEC(ZSTD(3)),
    `WorkspaceId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.workspace.id'] CODEC(ZSTD(3)),
    `EnvironmentId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.environment.id'] CODEC(ZSTD(3)),
    `ResourceId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.resource.id'] CODEC(ZSTD(3)),
    `RetentionDays` UInt32 MATERIALIZED toUInt32(ResourceAttributes['loco.retention.days']) CODEC(ZSTD(3)),
    `Replica` String MATERIALIZED ResourceAttributes['loco.replica'] CODEC(ZSTD(3)),
    `RunId` String MATERIALIZED ResourceAttributes['loco.run.id'] CODEC(ZSTD(3)),
    `LogIOStream` LowCardinality(String) MATERIALIZED LogAttributes['log.iostream'] CODEC(ZSTD(3)),
    `ResourceAttributeItems` Array(String) ALIAS arrayMap((arr) -> concat(arr.1, '=', arr.2), ResourceAttributes::Array(Tuple(String, String))),
    `ScopeAttributeItems` Array(String) ALIAS arrayMap((arr) -> concat(arr.1, '=', arr.2), ScopeAttributes::Array(Tuple(String, String))),
    `LogAttributeItems` Array(String) ALIAS arrayMap((arr) -> concat(arr.1, '=', arr.2), LogAttributes::Array(Tuple(String, String))),
    INDEX idx_organization_id OrganizationId TYPE text(tokenizer = 'array'),
    INDEX idx_trace_id TraceId TYPE text(tokenizer = 'array'),
    INDEX idx_res_attr_key mapKeys(ResourceAttributes) TYPE text(tokenizer = 'array'),
    INDEX idx_res_attr_items ResourceAttributeItems TYPE text(tokenizer = 'array'),
    INDEX idx_scope_attr_key mapKeys(ScopeAttributes) TYPE text(tokenizer = 'array'),
    INDEX idx_scope_attr_items ScopeAttributeItems TYPE text(tokenizer = 'array'),
    INDEX idx_log_attr_key mapKeys(LogAttributes) TYPE text(tokenizer = 'array'),
    INDEX idx_log_attr_items LogAttributeItems TYPE text(tokenizer = 'array'),
    INDEX idx_lower_body lower(Body) TYPE text(tokenizer = 'splitByNonAlpha')
)
ENGINE = MergeTree
PARTITION BY toDate(Timestamp)
ORDER BY (WorkspaceId, ResourceId, toStartOfFiveMinutes(Timestamp), Timestamp)
TTL toDateTime(least(toUnixTimestamp(Timestamp) + RetentionDays * 86400, 4294967295))
SETTINGS index_granularity = 8192, ttl_only_drop_parts = 0, enable_block_number_column = 1, enable_block_offset_column = 1;

-- Rows and uncompressed bytes each resource wrote to each telemetry table per day, filled by a view of each table.
CREATE TABLE IF NOT EXISTS ${DATABASE}.otel_storage
(
    `Day` Date,
    `Table` LowCardinality(String),
    `OrganizationId` LowCardinality(String),
    `WorkspaceId` LowCardinality(String),
    `ResourceId` LowCardinality(String),
    `RetentionDays` UInt32,
    `Rows` UInt64,
    `Bytes` UInt64
)
ENGINE = SummingMergeTree((Rows, Bytes))
PARTITION BY toYYYYMM(Day)
ORDER BY (WorkspaceId, OrganizationId, ResourceId, Table, Day, RetentionDays)
TTL toDateTime(least(toUnixTimestamp(toDateTime(Day)) + (RetentionDays + 1) * 86400, 4294967295));

CREATE MATERIALIZED VIEW IF NOT EXISTS ${DATABASE}.otel_logs_storage_mv
TO ${DATABASE}.otel_storage
DEFINER = CURRENT_USER SQL SECURITY DEFINER
AS SELECT toDate(Timestamp) AS Day, 'otel_logs' AS Table, OrganizationId, WorkspaceId, ResourceId, RetentionDays,
    count() AS Rows, sum(byteSize(*)) AS Bytes
FROM ${DATABASE}.otel_logs
GROUP BY Day, OrganizationId, WorkspaceId, ResourceId, RetentionDays;

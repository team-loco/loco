-- +goose NO TRANSACTION
-- +goose Up
-- Ingest stamps loco.retention.days from the organization's retention limits. least() caps the expiry
-- at the last DateTime, so a long retention cannot wrap around to an earlier one.
-- ClusterId is the resource's loco.cluster.id; on control-plane rows a data point's loco.cluster.id, which the
-- observability proxy's own metrics set to the sending cluster, takes its place. The projections group by these
-- columns because the projection optimizer cannot match map lookups as aggregate keys on the pinned server.
-- A lightweight delete on a table with projections fails unless the table rebuilds or drops them.
CREATE TABLE IF NOT EXISTS ${DATABASE}.otel_metrics_gauge
(
    `ResourceAttributes` Map(LowCardinality(String), String) CODEC(ZSTD(3)),
    `ResourceSchemaUrl` String CODEC(ZSTD(3)),
    `ScopeName` String CODEC(ZSTD(3)),
    `ScopeVersion` String CODEC(ZSTD(3)),
    `ScopeAttributes` Map(LowCardinality(String), String) CODEC(ZSTD(3)),
    `ScopeDroppedAttrCount` UInt32 CODEC(ZSTD(3)),
    `ScopeSchemaUrl` String CODEC(ZSTD(3)),
    `ServiceName` LowCardinality(String) CODEC(ZSTD(3)),
    `MetricName` LowCardinality(String) CODEC(ZSTD(3)),
    `MetricDescription` String CODEC(ZSTD(3)),
    `MetricUnit` String CODEC(ZSTD(3)),
    `Attributes` Map(LowCardinality(String), String) CODEC(ZSTD(3)),
    `StartTimeUnix` DateTime64(9) CODEC(Delta, ZSTD(3)),
    `TimeUnix` DateTime64(9) CODEC(Delta, ZSTD(3)),
    `Value` Float64 CODEC(ZSTD(3)),
    `Flags` UInt32 CODEC(ZSTD(3)),
    `Exemplars.FilteredAttributes` Array(Map(LowCardinality(String), String)) CODEC(ZSTD(3)),
    `Exemplars.TimeUnix` Array(DateTime64(9)) CODEC(ZSTD(3)),
    `Exemplars.Value` Array(Float64) CODEC(ZSTD(3)),
    `Exemplars.SpanId` Array(String) CODEC(ZSTD(3)),
    `Exemplars.TraceId` Array(String) CODEC(ZSTD(3)),
    `OrganizationId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.organization.id'] CODEC(ZSTD(3)),
    `WorkspaceId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.workspace.id'] CODEC(ZSTD(3)),
    `EnvironmentId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.environment.id'] CODEC(ZSTD(3)),
    `ResourceId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.resource.id'] CODEC(ZSTD(3)),
    `RetentionDays` UInt32 MATERIALIZED toUInt32(ResourceAttributes['loco.retention.days']) CODEC(ZSTD(3)),
    `ClusterId` LowCardinality(String) MATERIALIZED if(ResourceAttributes['loco.cluster.id'] = 'control-plane' AND Attributes['loco.cluster.id'] != '', Attributes['loco.cluster.id'], ResourceAttributes['loco.cluster.id']),
    `NodeName` LowCardinality(String) MATERIALIZED ResourceAttributes['k8s.node.name'],
    `CollectionInterval` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.collection.interval'],
    `Replica` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.replica'],
    INDEX idx_organization_id OrganizationId TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_res_attr_key mapKeys(ResourceAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_res_attr_value mapValues(ResourceAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_scope_attr_key mapKeys(ScopeAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_scope_attr_value mapValues(ScopeAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_attr_key mapKeys(Attributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_attr_value mapValues(Attributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_time_minmax TimeUnix TYPE minmax GRANULARITY 1,
    PROJECTION system_capacity_time
    (
        SELECT WorkspaceId, ClusterId, MetricName, TimeUnix, _part_offset
        ORDER BY (WorkspaceId, ClusterId, MetricName, TimeUnix)
    ),
    PROJECTION latest_system_node_capacity
    (
        SELECT WorkspaceId, ClusterId, MetricName, Flags, NodeName,
               argMax(Value, TimeUnix), max(TimeUnix), argMax(CollectionInterval, TimeUnix)
        GROUP BY WorkspaceId, ClusterId, MetricName, Flags, NodeName
    )
)
ENGINE = MergeTree
PARTITION BY toDate(TimeUnix)
ORDER BY (WorkspaceId, MetricName, ResourceId, cityHash64(Attributes), TimeUnix)
TTL toDateTime(least(toUnixTimestamp(TimeUnix) + RetentionDays * 86400, 4294967295))
SETTINGS index_granularity = 8192, ttl_only_drop_parts = 0, lightweight_mutation_projection_mode = 'rebuild';

CREATE TABLE IF NOT EXISTS ${DATABASE}.otel_metrics_sum
(
    `ResourceAttributes` Map(LowCardinality(String), String) CODEC(ZSTD(3)),
    `ResourceSchemaUrl` String CODEC(ZSTD(3)),
    `ScopeName` String CODEC(ZSTD(3)),
    `ScopeVersion` String CODEC(ZSTD(3)),
    `ScopeAttributes` Map(LowCardinality(String), String) CODEC(ZSTD(3)),
    `ScopeDroppedAttrCount` UInt32 CODEC(ZSTD(3)),
    `ScopeSchemaUrl` String CODEC(ZSTD(3)),
    `ServiceName` LowCardinality(String) CODEC(ZSTD(3)),
    `MetricName` LowCardinality(String) CODEC(ZSTD(3)),
    `MetricDescription` String CODEC(ZSTD(3)),
    `MetricUnit` String CODEC(ZSTD(3)),
    `Attributes` Map(LowCardinality(String), String) CODEC(ZSTD(3)),
    `StartTimeUnix` DateTime64(9) CODEC(Delta, ZSTD(3)),
    `TimeUnix` DateTime64(9) CODEC(Delta, ZSTD(3)),
    `Value` Float64 CODEC(ZSTD(3)),
    `Flags` UInt32 CODEC(ZSTD(3)),
    `Exemplars.FilteredAttributes` Array(Map(LowCardinality(String), String)) CODEC(ZSTD(3)),
    `Exemplars.TimeUnix` Array(DateTime64(9)) CODEC(ZSTD(3)),
    `Exemplars.Value` Array(Float64) CODEC(ZSTD(3)),
    `Exemplars.SpanId` Array(String) CODEC(ZSTD(3)),
    `Exemplars.TraceId` Array(String) CODEC(ZSTD(3)),
    `AggregationTemporality` Int32 CODEC(ZSTD(3)),
    `IsMonotonic` Bool CODEC(ZSTD(3)),
    `OrganizationId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.organization.id'] CODEC(ZSTD(3)),
    `WorkspaceId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.workspace.id'] CODEC(ZSTD(3)),
    `EnvironmentId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.environment.id'] CODEC(ZSTD(3)),
    `ResourceId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.resource.id'] CODEC(ZSTD(3)),
    `RetentionDays` UInt32 MATERIALIZED toUInt32(ResourceAttributes['loco.retention.days']) CODEC(ZSTD(3)),
    `ClusterId` LowCardinality(String) MATERIALIZED if(ResourceAttributes['loco.cluster.id'] = 'control-plane' AND Attributes['loco.cluster.id'] != '', Attributes['loco.cluster.id'], ResourceAttributes['loco.cluster.id']),
    `NodeName` LowCardinality(String) MATERIALIZED ResourceAttributes['k8s.node.name'],
    `Replica` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.replica'],
    INDEX idx_organization_id OrganizationId TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_res_attr_key mapKeys(ResourceAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_res_attr_value mapValues(ResourceAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_scope_attr_key mapKeys(ScopeAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_scope_attr_value mapValues(ScopeAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_attr_key mapKeys(Attributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_attr_value mapValues(Attributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_time_minmax TimeUnix TYPE minmax GRANULARITY 1
)
ENGINE = MergeTree
PARTITION BY toDate(TimeUnix)
ORDER BY (WorkspaceId, MetricName, ResourceId, cityHash64(Attributes), TimeUnix)
TTL toDateTime(least(toUnixTimestamp(TimeUnix) + RetentionDays * 86400, 4294967295))
SETTINGS index_granularity = 8192, ttl_only_drop_parts = 0;

CREATE TABLE IF NOT EXISTS ${DATABASE}.otel_metrics_histogram
(
    `ResourceAttributes` Map(LowCardinality(String), String) CODEC(ZSTD(3)),
    `ResourceSchemaUrl` String CODEC(ZSTD(3)),
    `ScopeName` String CODEC(ZSTD(3)),
    `ScopeVersion` String CODEC(ZSTD(3)),
    `ScopeAttributes` Map(LowCardinality(String), String) CODEC(ZSTD(3)),
    `ScopeDroppedAttrCount` UInt32 CODEC(ZSTD(3)),
    `ScopeSchemaUrl` String CODEC(ZSTD(3)),
    `ServiceName` LowCardinality(String) CODEC(ZSTD(3)),
    `MetricName` LowCardinality(String) CODEC(ZSTD(3)),
    `MetricDescription` String CODEC(ZSTD(3)),
    `MetricUnit` String CODEC(ZSTD(3)),
    `Attributes` Map(LowCardinality(String), String) CODEC(ZSTD(3)),
    `StartTimeUnix` DateTime64(9) CODEC(Delta, ZSTD(3)),
    `TimeUnix` DateTime64(9) CODEC(Delta, ZSTD(3)),
    `Count` UInt64 CODEC(Delta(8), ZSTD(3)),
    `Sum` Float64 CODEC(ZSTD(3)),
    `BucketCounts` Array(UInt64) CODEC(ZSTD(3)),
    `ExplicitBounds` Array(Float64) CODEC(ZSTD(3)),
    `Exemplars.FilteredAttributes` Array(Map(LowCardinality(String), String)) CODEC(ZSTD(3)),
    `Exemplars.TimeUnix` Array(DateTime64(9)) CODEC(ZSTD(3)),
    `Exemplars.Value` Array(Float64) CODEC(ZSTD(3)),
    `Exemplars.SpanId` Array(String) CODEC(ZSTD(3)),
    `Exemplars.TraceId` Array(String) CODEC(ZSTD(3)),
    `Flags` UInt32 CODEC(ZSTD(3)),
    `Min` Float64 CODEC(ZSTD(3)),
    `Max` Float64 CODEC(ZSTD(3)),
    `AggregationTemporality` Int32 CODEC(ZSTD(3)),
    `OrganizationId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.organization.id'] CODEC(ZSTD(3)),
    `WorkspaceId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.workspace.id'] CODEC(ZSTD(3)),
    `EnvironmentId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.environment.id'] CODEC(ZSTD(3)),
    `ResourceId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.resource.id'] CODEC(ZSTD(3)),
    `RetentionDays` UInt32 MATERIALIZED toUInt32(ResourceAttributes['loco.retention.days']) CODEC(ZSTD(3)),
    `ClusterId` LowCardinality(String) MATERIALIZED if(ResourceAttributes['loco.cluster.id'] = 'control-plane' AND Attributes['loco.cluster.id'] != '', Attributes['loco.cluster.id'], ResourceAttributes['loco.cluster.id']),
    `NodeName` LowCardinality(String) MATERIALIZED ResourceAttributes['k8s.node.name'],
    `Replica` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.replica'],
    INDEX idx_organization_id OrganizationId TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_res_attr_key mapKeys(ResourceAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_res_attr_value mapValues(ResourceAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_scope_attr_key mapKeys(ScopeAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_scope_attr_value mapValues(ScopeAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_attr_key mapKeys(Attributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_attr_value mapValues(Attributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_time_minmax TimeUnix TYPE minmax GRANULARITY 1
)
ENGINE = MergeTree
PARTITION BY toDate(TimeUnix)
ORDER BY (WorkspaceId, MetricName, ResourceId, cityHash64(Attributes), TimeUnix)
TTL toDateTime(least(toUnixTimestamp(TimeUnix) + RetentionDays * 86400, 4294967295))
SETTINGS index_granularity = 8192, ttl_only_drop_parts = 0;

CREATE TABLE IF NOT EXISTS ${DATABASE}.otel_metrics_exponential_histogram
(
    `ResourceAttributes` Map(LowCardinality(String), String) CODEC(ZSTD(3)),
    `ResourceSchemaUrl` String CODEC(ZSTD(3)),
    `ScopeName` String CODEC(ZSTD(3)),
    `ScopeVersion` String CODEC(ZSTD(3)),
    `ScopeAttributes` Map(LowCardinality(String), String) CODEC(ZSTD(3)),
    `ScopeDroppedAttrCount` UInt32 CODEC(ZSTD(3)),
    `ScopeSchemaUrl` String CODEC(ZSTD(3)),
    `ServiceName` LowCardinality(String) CODEC(ZSTD(3)),
    `MetricName` LowCardinality(String) CODEC(ZSTD(3)),
    `MetricDescription` String CODEC(ZSTD(3)),
    `MetricUnit` String CODEC(ZSTD(3)),
    `Attributes` Map(LowCardinality(String), String) CODEC(ZSTD(3)),
    `StartTimeUnix` DateTime64(9) CODEC(Delta, ZSTD(3)),
    `TimeUnix` DateTime64(9) CODEC(Delta, ZSTD(3)),
    `Count` UInt64 CODEC(Delta(8), ZSTD(3)),
    `Sum` Float64 CODEC(ZSTD(3)),
    `Scale` Int32 CODEC(ZSTD(3)),
    `ZeroCount` UInt64 CODEC(ZSTD(3)),
    `PositiveOffset` Int32 CODEC(ZSTD(3)),
    `PositiveBucketCounts` Array(UInt64) CODEC(ZSTD(3)),
    `NegativeOffset` Int32 CODEC(ZSTD(3)),
    `NegativeBucketCounts` Array(UInt64) CODEC(ZSTD(3)),
    `Exemplars.FilteredAttributes` Array(Map(LowCardinality(String), String)) CODEC(ZSTD(3)),
    `Exemplars.TimeUnix` Array(DateTime64(9)) CODEC(ZSTD(3)),
    `Exemplars.Value` Array(Float64) CODEC(ZSTD(3)),
    `Exemplars.SpanId` Array(String) CODEC(ZSTD(3)),
    `Exemplars.TraceId` Array(String) CODEC(ZSTD(3)),
    `Flags` UInt32 CODEC(ZSTD(3)),
    `Min` Float64 CODEC(ZSTD(3)),
    `Max` Float64 CODEC(ZSTD(3)),
    `AggregationTemporality` Int32 CODEC(ZSTD(3)),
    `OrganizationId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.organization.id'] CODEC(ZSTD(3)),
    `WorkspaceId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.workspace.id'] CODEC(ZSTD(3)),
    `EnvironmentId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.environment.id'] CODEC(ZSTD(3)),
    `ResourceId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.resource.id'] CODEC(ZSTD(3)),
    `RetentionDays` UInt32 MATERIALIZED toUInt32(ResourceAttributes['loco.retention.days']) CODEC(ZSTD(3)),
    INDEX idx_organization_id OrganizationId TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_res_attr_key mapKeys(ResourceAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_res_attr_value mapValues(ResourceAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_scope_attr_key mapKeys(ScopeAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_scope_attr_value mapValues(ScopeAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_attr_key mapKeys(Attributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_attr_value mapValues(Attributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_time_minmax TimeUnix TYPE minmax GRANULARITY 1
)
ENGINE = MergeTree
PARTITION BY toDate(TimeUnix)
ORDER BY (WorkspaceId, MetricName, ResourceId, cityHash64(Attributes), TimeUnix)
TTL toDateTime(least(toUnixTimestamp(TimeUnix) + RetentionDays * 86400, 4294967295))
SETTINGS index_granularity = 8192, ttl_only_drop_parts = 0;

CREATE TABLE IF NOT EXISTS ${DATABASE}.otel_metrics_summary
(
    `ResourceAttributes` Map(LowCardinality(String), String) CODEC(ZSTD(3)),
    `ResourceSchemaUrl` String CODEC(ZSTD(3)),
    `ScopeName` String CODEC(ZSTD(3)),
    `ScopeVersion` String CODEC(ZSTD(3)),
    `ScopeAttributes` Map(LowCardinality(String), String) CODEC(ZSTD(3)),
    `ScopeDroppedAttrCount` UInt32 CODEC(ZSTD(3)),
    `ScopeSchemaUrl` String CODEC(ZSTD(3)),
    `ServiceName` LowCardinality(String) CODEC(ZSTD(3)),
    `MetricName` LowCardinality(String) CODEC(ZSTD(3)),
    `MetricDescription` String CODEC(ZSTD(3)),
    `MetricUnit` String CODEC(ZSTD(3)),
    `Attributes` Map(LowCardinality(String), String) CODEC(ZSTD(3)),
    `StartTimeUnix` DateTime64(9) CODEC(Delta, ZSTD(3)),
    `TimeUnix` DateTime64(9) CODEC(Delta, ZSTD(3)),
    `Count` UInt64 CODEC(Delta(8), ZSTD(3)),
    `Sum` Float64 CODEC(ZSTD(3)),
    `ValueAtQuantiles.Quantile` Array(Float64) CODEC(ZSTD(3)),
    `ValueAtQuantiles.Value` Array(Float64) CODEC(ZSTD(3)),
    `Flags` UInt32 CODEC(ZSTD(3)),
    `OrganizationId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.organization.id'] CODEC(ZSTD(3)),
    `WorkspaceId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.workspace.id'] CODEC(ZSTD(3)),
    `EnvironmentId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.environment.id'] CODEC(ZSTD(3)),
    `ResourceId` LowCardinality(String) MATERIALIZED ResourceAttributes['loco.resource.id'] CODEC(ZSTD(3)),
    `RetentionDays` UInt32 MATERIALIZED toUInt32(ResourceAttributes['loco.retention.days']) CODEC(ZSTD(3)),
    INDEX idx_organization_id OrganizationId TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_res_attr_key mapKeys(ResourceAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_res_attr_value mapValues(ResourceAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_scope_attr_key mapKeys(ScopeAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_scope_attr_value mapValues(ScopeAttributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_attr_key mapKeys(Attributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_attr_value mapValues(Attributes) TYPE bloom_filter(0.01) GRANULARITY 1,
    INDEX idx_time_minmax TimeUnix TYPE minmax GRANULARITY 1
)
ENGINE = MergeTree
PARTITION BY toDate(TimeUnix)
ORDER BY (WorkspaceId, MetricName, ResourceId, cityHash64(Attributes), TimeUnix)
TTL toDateTime(least(toUnixTimestamp(TimeUnix) + RetentionDays * 86400, 4294967295))
SETTINGS index_granularity = 8192, ttl_only_drop_parts = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS ${DATABASE}.otel_metrics_gauge_storage_mv
TO ${DATABASE}.otel_storage
DEFINER = CURRENT_USER SQL SECURITY DEFINER
AS SELECT toDate(TimeUnix) AS Day, 'otel_metrics_gauge' AS Table, OrganizationId, WorkspaceId, ResourceId, RetentionDays,
    count() AS Rows, sum(byteSize(*)) AS Bytes
FROM ${DATABASE}.otel_metrics_gauge
GROUP BY Day, OrganizationId, WorkspaceId, ResourceId, RetentionDays;

CREATE MATERIALIZED VIEW IF NOT EXISTS ${DATABASE}.otel_metrics_sum_storage_mv
TO ${DATABASE}.otel_storage
DEFINER = CURRENT_USER SQL SECURITY DEFINER
AS SELECT toDate(TimeUnix) AS Day, 'otel_metrics_sum' AS Table, OrganizationId, WorkspaceId, ResourceId, RetentionDays,
    count() AS Rows, sum(byteSize(*)) AS Bytes
FROM ${DATABASE}.otel_metrics_sum
GROUP BY Day, OrganizationId, WorkspaceId, ResourceId, RetentionDays;

CREATE MATERIALIZED VIEW IF NOT EXISTS ${DATABASE}.otel_metrics_histogram_storage_mv
TO ${DATABASE}.otel_storage
DEFINER = CURRENT_USER SQL SECURITY DEFINER
AS SELECT toDate(TimeUnix) AS Day, 'otel_metrics_histogram' AS Table, OrganizationId, WorkspaceId, ResourceId, RetentionDays,
    count() AS Rows, sum(byteSize(*)) AS Bytes
FROM ${DATABASE}.otel_metrics_histogram
GROUP BY Day, OrganizationId, WorkspaceId, ResourceId, RetentionDays;

CREATE MATERIALIZED VIEW IF NOT EXISTS ${DATABASE}.otel_metrics_exponential_histogram_storage_mv
TO ${DATABASE}.otel_storage
DEFINER = CURRENT_USER SQL SECURITY DEFINER
AS SELECT toDate(TimeUnix) AS Day, 'otel_metrics_exponential_histogram' AS Table, OrganizationId, WorkspaceId, ResourceId, RetentionDays,
    count() AS Rows, sum(byteSize(*)) AS Bytes
FROM ${DATABASE}.otel_metrics_exponential_histogram
GROUP BY Day, OrganizationId, WorkspaceId, ResourceId, RetentionDays;

CREATE MATERIALIZED VIEW IF NOT EXISTS ${DATABASE}.otel_metrics_summary_storage_mv
TO ${DATABASE}.otel_storage
DEFINER = CURRENT_USER SQL SECURITY DEFINER
AS SELECT toDate(TimeUnix) AS Day, 'otel_metrics_summary' AS Table, OrganizationId, WorkspaceId, ResourceId, RetentionDays,
    count() AS Rows, sum(byteSize(*)) AS Bytes
FROM ${DATABASE}.otel_metrics_summary
GROUP BY Day, OrganizationId, WorkspaceId, ResourceId, RetentionDays;

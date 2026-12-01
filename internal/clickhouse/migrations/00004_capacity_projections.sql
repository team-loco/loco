-- +goose NO TRANSACTION
-- +goose Up
-- The projection optimizer cannot match map lookups as aggregate keys on the pinned server.
-- ClusterId is the resource's loco.cluster.id; on control-plane rows a data point's loco.cluster.id, which the
-- observability proxy's own metrics set to the sending cluster, takes its place.
ALTER TABLE ${DATABASE}.otel_metrics_gauge
    ADD COLUMN IF NOT EXISTS ClusterId LowCardinality(String) MATERIALIZED if(ResourceAttributes['loco.cluster.id'] = 'control-plane' AND Attributes['loco.cluster.id'] != '', Attributes['loco.cluster.id'], ResourceAttributes['loco.cluster.id']),
    ADD COLUMN IF NOT EXISTS NodeName LowCardinality(String) MATERIALIZED ResourceAttributes['k8s.node.name'],
    ADD COLUMN IF NOT EXISTS CollectionInterval LowCardinality(String) MATERIALIZED ResourceAttributes['loco.collection.interval'],
    ADD COLUMN IF NOT EXISTS PodName LowCardinality(String) MATERIALIZED ResourceAttributes['k8s.pod.name'];
ALTER TABLE ${DATABASE}.otel_metrics_sum
    ADD COLUMN IF NOT EXISTS ClusterId LowCardinality(String) MATERIALIZED if(ResourceAttributes['loco.cluster.id'] = 'control-plane' AND Attributes['loco.cluster.id'] != '', Attributes['loco.cluster.id'], ResourceAttributes['loco.cluster.id']),
    ADD COLUMN IF NOT EXISTS NodeName LowCardinality(String) MATERIALIZED ResourceAttributes['k8s.node.name'],
    ADD COLUMN IF NOT EXISTS PodName LowCardinality(String) MATERIALIZED ResourceAttributes['k8s.pod.name'];
ALTER TABLE ${DATABASE}.otel_metrics_histogram
    ADD COLUMN IF NOT EXISTS ClusterId LowCardinality(String) MATERIALIZED if(ResourceAttributes['loco.cluster.id'] = 'control-plane' AND Attributes['loco.cluster.id'] != '', Attributes['loco.cluster.id'], ResourceAttributes['loco.cluster.id']),
    ADD COLUMN IF NOT EXISTS NodeName LowCardinality(String) MATERIALIZED ResourceAttributes['k8s.node.name'],
    ADD COLUMN IF NOT EXISTS PodName LowCardinality(String) MATERIALIZED ResourceAttributes['k8s.pod.name'];

ALTER TABLE ${DATABASE}.otel_metrics_gauge ADD PROJECTION IF NOT EXISTS system_capacity_time
(
        SELECT WorkspaceId, ClusterId,
               MetricName, TimeUnix, _part_offset
        ORDER BY (WorkspaceId, ClusterId, MetricName, TimeUnix)
    );
ALTER TABLE ${DATABASE}.otel_metrics_gauge MATERIALIZE PROJECTION system_capacity_time;

ALTER TABLE ${DATABASE}.otel_metrics_gauge ADD PROJECTION IF NOT EXISTS latest_system_node_capacity
(
        SELECT WorkspaceId, ClusterId, MetricName, Flags,
               NodeName,
               argMax(Value, TimeUnix), max(TimeUnix),
               argMax(CollectionInterval, TimeUnix)
        GROUP BY WorkspaceId, ClusterId, MetricName, Flags,
                 NodeName
    );
ALTER TABLE ${DATABASE}.otel_metrics_gauge MATERIALIZE PROJECTION latest_system_node_capacity;

-- +goose Down
ALTER TABLE ${DATABASE}.otel_metrics_gauge DROP PROJECTION IF EXISTS latest_system_node_capacity;
ALTER TABLE ${DATABASE}.otel_metrics_gauge DROP PROJECTION IF EXISTS system_capacity_time;
ALTER TABLE ${DATABASE}.otel_metrics_histogram
    DROP COLUMN IF EXISTS PodName,
    DROP COLUMN IF EXISTS NodeName,
    DROP COLUMN IF EXISTS ClusterId;
ALTER TABLE ${DATABASE}.otel_metrics_sum
    DROP COLUMN IF EXISTS PodName,
    DROP COLUMN IF EXISTS NodeName,
    DROP COLUMN IF EXISTS ClusterId;
ALTER TABLE ${DATABASE}.otel_metrics_gauge
    DROP COLUMN IF EXISTS PodName,
    DROP COLUMN IF EXISTS CollectionInterval,
    DROP COLUMN IF EXISTS NodeName,
    DROP COLUMN IF EXISTS ClusterId;

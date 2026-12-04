-- +goose NO TRANSACTION
-- +goose Up
ALTER TABLE ${DATABASE}.otel_metrics_exponential_histogram
    ADD COLUMN IF NOT EXISTS ClusterId LowCardinality(String) MATERIALIZED if(ResourceAttributes['loco.cluster.id'] = 'control-plane' AND Attributes['loco.cluster.id'] != '', Attributes['loco.cluster.id'], ResourceAttributes['loco.cluster.id']),
    ADD COLUMN IF NOT EXISTS NodeName LowCardinality(String) MATERIALIZED ResourceAttributes['k8s.node.name'],
    ADD COLUMN IF NOT EXISTS PodName LowCardinality(String) MATERIALIZED ResourceAttributes['k8s.pod.name'];

-- +goose Down
ALTER TABLE ${DATABASE}.otel_metrics_exponential_histogram
    DROP COLUMN IF EXISTS PodName,
    DROP COLUMN IF EXISTS NodeName,
    DROP COLUMN IF EXISTS ClusterId;

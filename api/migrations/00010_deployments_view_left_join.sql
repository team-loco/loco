-- +goose Up
-- The aggregate always returns one row, and PostgreSQL skips an unused LEFT JOIN, so a query that
-- reads neither status nor ready does not compute them.
CREATE OR REPLACE VIEW deployments AS
SELECT d.*, state.status,
       (state.status IN ('running','degraded') AND NOT EXISTS (
           SELECT 1 FROM deployment_regions r WHERE r.deployment_id = d.id
           AND r.status IN ('running','degraded') AND NOT r.deployed))::boolean AS ready
FROM deployment_requests d
LEFT JOIN LATERAL (
    SELECT CASE
        WHEN d.canceled_by_audit_id IS NOT NULL OR count(*) FILTER (WHERE r.status <> 'canceled') = 0 THEN 'canceled'
        WHEN bool_and(r.status = 'pending') FILTER (WHERE r.status <> 'canceled') THEN 'building'
        WHEN bool_or(r.status = 'failed') THEN 'failed'
        WHEN bool_or(r.status IN ('pending','deploying')) THEN 'deploying'
        WHEN bool_or(r.status = 'degraded') THEN 'degraded'
        WHEN bool_or(r.status = 'running') THEN 'running'
        ELSE 'superseded' END::deployment_status AS status
    FROM deployment_regions r WHERE r.deployment_id = d.id
) state ON true;

-- +goose Down
CREATE OR REPLACE VIEW deployments AS
SELECT d.*, state.status,
       (state.status IN ('running','degraded') AND NOT EXISTS (
           SELECT 1 FROM deployment_regions r WHERE r.deployment_id = d.id
           AND r.status IN ('running','degraded') AND NOT r.deployed))::boolean AS ready
FROM deployment_requests d
CROSS JOIN LATERAL (
    SELECT CASE
        WHEN d.canceled_by_audit_id IS NOT NULL OR count(*) FILTER (WHERE r.status <> 'canceled') = 0 THEN 'canceled'
        WHEN bool_and(r.status = 'pending') FILTER (WHERE r.status <> 'canceled') THEN 'building'
        WHEN bool_or(r.status = 'failed') THEN 'failed'
        WHEN bool_or(r.status IN ('pending','deploying')) THEN 'deploying'
        WHEN bool_or(r.status = 'degraded') THEN 'degraded'
        WHEN bool_or(r.status = 'running') THEN 'running'
        ELSE 'superseded' END::deployment_status AS status
    FROM deployment_regions r WHERE r.deployment_id = d.id
) state;

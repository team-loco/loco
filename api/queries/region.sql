-- name: UpsertRegion :exec
INSERT INTO regions (code) VALUES ($1) ON CONFLICT (code) DO NOTHING;

-- name: NextRegionNumber :one
SELECT (COALESCE(MAX(substring(code FROM '[0-9]+$')::int), 0) + 1)::int
FROM regions WHERE code ~ ('^' || sqlc.arg(prefix)::text || '-[0-9]+$');

-- name: RegionExists :one
SELECT EXISTS (SELECT 1 FROM regions WHERE code = $1)::boolean;

-- name: IsLiveRegion :one
SELECT EXISTS (SELECT 1 FROM clusters WHERE region = $1 AND removed_at IS NULL)::boolean;

-- name: ListAdminRegions :many
SELECT r.code, (count(c.id) FILTER (WHERE c.removed_at IS NULL))::int AS cluster_count
FROM regions r LEFT JOIN clusters c ON c.region = r.code
GROUP BY r.code ORDER BY r.code;

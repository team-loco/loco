-- ListServiceMapBoxes lists every box with a place or an icon when resource_ids is null.
-- name: ListServiceMapBoxes :many
SELECT b.*
FROM service_map_boxes b
WHERE b.environment_id = sqlc.arg('environment_id')
    AND num_nonnulls(b.x, b.icon) > 0
    AND (sqlc.narg('resource_ids')::uuid[] IS NULL OR b.resource_id = ANY(sqlc.narg('resource_ids')::uuid[]));

-- name: GetServiceMapInternet :one
SELECT * FROM service_map_internet WHERE environment_id = $1;

-- SaveServiceMapBoxes writes the boxes whose resource is in the workspace and, when readable_ids is
-- set, in it. A box that is not placed keeps its stored position, and one with an empty icon its icon.
-- A resource in unplaced_ids takes the position only when it has none stored.
-- Rows are written in one order, which keeps overlapping saves from deadlocking.
-- name: SaveServiceMapBoxes :execrows
INSERT INTO service_map_boxes AS stored (environment_id, resource_id, x, y, icon)
SELECT sqlc.arg('environment_id')::uuid, r.id,
    CASE WHEN box.placed THEN box.x END, CASE WHEN box.placed THEN box.y END,
    NULLIF(box.icon, '')::service_map_icon
FROM (
    SELECT unnest(sqlc.arg('resource_ids')::uuid[]) AS resource_id,
        unnest(sqlc.arg('placed')::boolean[]) AS placed,
        unnest(sqlc.arg('xs')::int[]) AS x,
        unnest(sqlc.arg('ys')::int[]) AS y,
        unnest(sqlc.arg('icons')::text[]) AS icon
) box
JOIN resources r ON r.id = box.resource_id
WHERE r.workspace_id = sqlc.arg('workspace_id')
    AND (sqlc.narg('readable_ids')::uuid[] IS NULL OR r.id = ANY(sqlc.narg('readable_ids')::uuid[]))
ORDER BY r.id
ON CONFLICT (environment_id, resource_id)
DO UPDATE SET
    x = CASE WHEN stored.resource_id = ANY(sqlc.arg('unplaced_ids')::uuid[])
        THEN COALESCE(stored.x, EXCLUDED.x) ELSE COALESCE(EXCLUDED.x, stored.x) END,
    y = CASE WHEN stored.resource_id = ANY(sqlc.arg('unplaced_ids')::uuid[])
        THEN COALESCE(stored.y, EXCLUDED.y) ELSE COALESCE(EXCLUDED.y, stored.y) END,
    icon = COALESCE(EXCLUDED.icon, stored.icon);

-- SaveServiceMapInternet places the Internet's box. An unplaced one takes the position only when none is stored.
-- It runs after SaveServiceMapBoxes in a save, which keeps overlapping saves from deadlocking.
-- name: SaveServiceMapInternet :exec
INSERT INTO service_map_internet (environment_id, x, y)
VALUES (sqlc.arg('environment_id'), sqlc.arg('x'), sqlc.arg('y'))
ON CONFLICT (environment_id) DO UPDATE SET x = EXCLUDED.x, y = EXCLUDED.y
WHERE NOT sqlc.arg('unplaced')::boolean;

-- ClearServiceMapPositions keeps the icons, and the rows of boxes that have none.
-- It locks the rows in the order a save writes them, the Internet's last, which keeps the two from deadlocking.
-- Counting the placed boxes locks them all before the Internet's row.
-- name: ClearServiceMapPositions :exec
WITH placed AS (
    SELECT resource_id FROM service_map_boxes
    WHERE environment_id = sqlc.arg('environment_id') AND x IS NOT NULL
    ORDER BY resource_id
    FOR UPDATE
), internet AS (
    DELETE FROM service_map_internet
    WHERE environment_id = sqlc.arg('environment_id') AND (SELECT COUNT(*) FROM placed) >= 0
)
UPDATE service_map_boxes b SET x = NULL, y = NULL
FROM placed
WHERE b.environment_id = sqlc.arg('environment_id') AND b.resource_id = placed.resource_id;

-- ListServiceMapBoxes lists every box with a place or an icon when resource_ids is null.
-- name: ListServiceMapBoxes :many
SELECT b.*
FROM service_map_boxes b
WHERE b.environment_id = sqlc.arg('environment_id')
    AND num_nonnulls(b.x, b.icon) > 0
    AND (sqlc.narg('resource_ids')::uuid[] IS NULL OR b.resource_id = ANY(sqlc.narg('resource_ids')::uuid[]));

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

-- ClearServiceMapPositions keeps the icons, and the rows of boxes that have none.
-- It locks the rows in the order SaveServiceMapBoxes writes them, which keeps the two from deadlocking.
-- name: ClearServiceMapPositions :exec
WITH placed AS (
    SELECT resource_id FROM service_map_boxes
    WHERE environment_id = sqlc.arg('environment_id') AND x IS NOT NULL
    ORDER BY resource_id
    FOR UPDATE
)
UPDATE service_map_boxes b SET x = NULL, y = NULL
FROM placed
WHERE b.environment_id = sqlc.arg('environment_id') AND b.resource_id = placed.resource_id;

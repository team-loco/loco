-- name: GetUserPreferences :many
SELECT a.workspace_id, a.environment_id, a.settings
FROM user_preferences a
WHERE a.user_id = sqlc.arg('user_id') AND a.workspace_id IS NULL AND a.environment_id IS NULL
UNION ALL
SELECT w.workspace_id, w.environment_id, w.settings
FROM user_preferences w
WHERE w.user_id = sqlc.arg('user_id')
    AND w.workspace_id = sqlc.narg('workspace_id')::uuid AND w.environment_id IS NULL
UNION ALL
SELECT e.workspace_id, e.environment_id, e.settings
FROM user_preferences e
WHERE e.user_id = sqlc.arg('user_id')
    AND e.workspace_id IS NULL AND e.environment_id = sqlc.narg('environment_id')::uuid;

-- MergeUserPreferences replaces the settings the patch names; a null takes one back to its default.
-- name: MergeUserPreferences :exec
INSERT INTO user_preferences AS stored (user_id, workspace_id, environment_id, settings)
VALUES (sqlc.arg('user_id'), sqlc.narg('workspace_id'), sqlc.narg('environment_id'), sqlc.arg('settings'))
ON CONFLICT (user_id, workspace_id, environment_id)
DO UPDATE SET settings = stored.settings || EXCLUDED.settings;

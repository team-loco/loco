-- name: GetEnvironmentKey :one
SELECT * FROM environment_keys WHERE environment_id = $1;

-- name: InsertEnvironmentKey :one
INSERT INTO environment_keys (environment_id, provider, kek_id, wrapped_dek, format_version)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (environment_id) DO NOTHING
RETURNING *;

-- name: SetLockTimeout :exec
SELECT set_config('lock_timeout', sqlc.arg(timeout)::text, true);

-- name: ResetLockTimeout :exec
SET LOCAL lock_timeout TO DEFAULT;

-- name: LockEnvironmentKey :one
SELECT * FROM environment_keys WHERE environment_id = $1 FOR UPDATE;

-- name: ShareEnvironmentKeys :many
-- Holds the environments' keys against a rewrap, in environment order.
SELECT * FROM environment_keys
WHERE environment_id = ANY(sqlc.arg(environment_ids)::uuid[])
ORDER BY environment_id
FOR SHARE;

-- name: ListEnvironmentSecretEnvs :many
-- The secret variables of the latest deployment that was not canceled of each service and job
-- with settings in the environment. An explicit cancel is checked first: it makes the status
-- canceled, without the view computing it.
SELECT d.secret_env
FROM resource_environments re
JOIN resources r ON r.id = re.resource_id
JOIN LATERAL (
    SELECT dd.secret_env FROM deployments dd
    WHERE dd.resource_id = re.resource_id AND dd.environment_id = re.environment_id
      AND dd.canceled_by_audit_id IS NULL AND dd.status <> 'canceled'
    ORDER BY dd.created_at DESC, dd.id DESC
    LIMIT 1
) d ON true
WHERE re.environment_id = sqlc.arg(environment_id)
  AND r.type IN ('service', 'job')
  AND d.secret_env <> '{}'::jsonb;

-- name: GetResourceSecretEnv :many
-- The secret variables of the resource's latest deployment in the environment that was not
-- canceled, as ListEnvironmentSecretEnvs reads each one.
SELECT dd.secret_env FROM deployments dd
WHERE dd.resource_id = sqlc.arg(resource_id) AND dd.environment_id = sqlc.arg(environment_id)
  AND dd.canceled_by_audit_id IS NULL AND dd.status <> 'canceled'
ORDER BY dd.created_at DESC, dd.id DESC
LIMIT 1;

-- name: RewrapEnvironmentKey :execrows
UPDATE environment_keys
SET provider = sqlc.arg(provider),
    kek_id = sqlc.arg(kek_id),
    wrapped_dek = sqlc.arg(wrapped_dek),
    rewrapped_at = NOW()
WHERE environment_id = sqlc.arg(environment_id)
  AND wrapped_dek = sqlc.arg(previous_wrapped_dek);

-- name: ListEnvironmentKeys :many
SELECT * FROM environment_keys ORDER BY environment_id;

-- name: ListSecretSizes :many
SELECT name, octet_length(ciphertext)::bigint AS ciphertext_bytes
FROM secrets
WHERE environment_id = $1
ORDER BY name;

-- name: ListSecrets :many
-- Who last set each secret: the user, or the entity that owns the token that set it.
SELECT s.name, s.version,
       (CASE WHEN a.principal_type = 'api_token' THEN a.token_owner_type::text ELSE a.principal_type::text END)::text AS updated_by_type,
       COALESCE(a.token_owner_id, a.principal_id)::uuid AS updated_by_id,
       s.created_at, s.updated_at
FROM secrets s
JOIN audit_log a ON a.id = s.updated_by_audit_id
WHERE s.environment_id = $1 AND s.resource_id IS NULL
ORDER BY s.name;

-- name: CountSecrets :one
SELECT COUNT(*) FROM secrets WHERE environment_id = $1 AND resource_id IS NULL;

-- name: ListSecretCiphertexts :many
SELECT name, version, nonce, ciphertext, format_version, resource_id
FROM secrets
WHERE environment_id = $1 AND name = ANY(sqlc.arg(names)::text[])
ORDER BY name;

-- name: UpsertSecrets :exec
INSERT INTO secrets (environment_id, name, version, nonce, ciphertext, format_version,
                     created_by_audit_id, updated_by_audit_id)
SELECT sqlc.arg(environment_id),
       unnest(sqlc.arg(names)::text[]),
       unnest(sqlc.arg(versions)::int[]),
       unnest(sqlc.arg(nonces)::bytea[]),
       unnest(sqlc.arg(ciphertexts)::bytea[]),
       unnest(sqlc.arg(format_versions)::smallint[]),
       sqlc.arg(audit_id),
       sqlc.arg(audit_id)
ON CONFLICT (environment_id, name) DO UPDATE
SET version = EXCLUDED.version,
    nonce = EXCLUDED.nonce,
    ciphertext = EXCLUDED.ciphertext,
    format_version = EXCLUDED.format_version,
    updated_by_audit_id = EXCLUDED.updated_by_audit_id,
    updated_at = NOW();

-- name: DeleteSecrets :many
DELETE FROM secrets
WHERE environment_id = $1 AND name = ANY(sqlc.arg(names)::text[]) AND resource_id IS NULL
RETURNING name;

-- name: ListPlacementSecretEnvs :many
SELECT id, secret_env
FROM placements
WHERE environment_id = $1 AND NOT desired_deleted AND secret_env <> '{}'::jsonb
ORDER BY id;

-- name: ListEnvironmentSecretCiphertexts :many
SELECT name, version, nonce, ciphertext, format_version, resource_id
FROM secrets
WHERE environment_id = $1
ORDER BY name;

-- name: ReencryptSecrets :execrows
UPDATE secrets s
SET nonce = v.nonce,
    ciphertext = v.ciphertext
FROM (
    SELECT unnest(sqlc.arg(names)::text[]) AS name,
           unnest(sqlc.arg(nonces)::bytea[]) AS nonce,
           unnest(sqlc.arg(ciphertexts)::bytea[]) AS ciphertext
) AS v
WHERE s.environment_id = sqlc.arg(environment_id)
  AND s.name = v.name;

-- name: ListEnvironmentTargets :many
-- Every resource of the workspace with what references to it read in the environment: its latest
-- deployment there that was not canceled, its domain there and, for a bucket, its name and keys.
SELECT r.id, r.slug, r.type,
       d.spec AS deployment_spec,
       d.secret_env AS secret_env,
       dom.domain AS domain,
       dom.app_domain AS app_domain,
       b.bucket_name AS bucket_name,
       b.access_key_id AS bucket_access_key_id,
       b.keys_created_at AS bucket_keys_created_at,
       b.previous_expires_at AS bucket_previous_keys_expire_at
FROM resources r
LEFT JOIN LATERAL (
    SELECT dd.spec, dd.secret_env FROM deployments dd
    WHERE dd.resource_id = r.id AND dd.environment_id = sqlc.arg(environment_id) AND dd.status <> 'canceled'
    ORDER BY dd.created_at DESC, dd.id DESC
    LIMIT 1
) d ON true
LEFT JOIN resource_domains dom
    ON dom.resource_id = r.id AND dom.environment_id = sqlc.arg(environment_id)
LEFT JOIN buckets b
    ON b.resource_id = r.id AND b.environment_id = sqlc.arg(environment_id)
WHERE r.workspace_id = sqlc.arg(workspace_id)
ORDER BY r.slug;

-- name: GetEnvironmentTarget :one
-- One resource of the workspace with what references to it read in the environment, as
-- ListEnvironmentTargets reads each one.
SELECT r.id, r.slug, r.type,
       d.spec AS deployment_spec,
       d.secret_env AS secret_env,
       dom.domain AS domain,
       dom.app_domain AS app_domain,
       b.bucket_name AS bucket_name,
       b.access_key_id AS bucket_access_key_id,
       b.keys_created_at AS bucket_keys_created_at,
       b.previous_expires_at AS bucket_previous_keys_expire_at
FROM resources r
LEFT JOIN LATERAL (
    SELECT dd.spec, dd.secret_env FROM deployments dd
    WHERE dd.resource_id = r.id AND dd.environment_id = sqlc.arg(environment_id) AND dd.status <> 'canceled'
    ORDER BY dd.created_at DESC, dd.id DESC
    LIMIT 1
) d ON true
LEFT JOIN resource_domains dom
    ON dom.resource_id = r.id AND dom.environment_id = sqlc.arg(environment_id)
LEFT JOIN buckets b
    ON b.resource_id = r.id AND b.environment_id = sqlc.arg(environment_id)
WHERE r.id = sqlc.arg(resource_id) AND r.workspace_id = sqlc.arg(workspace_id);

-- name: UpsertBucketSecret :execrows
-- Stores one application key a bucket owns under name; a row someone else owns stays as it is.
INSERT INTO secrets (environment_id, resource_id, name, version, nonce, ciphertext, format_version,
                     created_by_audit_id, updated_by_audit_id)
VALUES (sqlc.arg(environment_id), sqlc.arg(resource_id), sqlc.arg(name), sqlc.arg(version), sqlc.arg(nonce),
        sqlc.arg(ciphertext), sqlc.arg(format_version), sqlc.arg(audit_id), sqlc.arg(audit_id))
ON CONFLICT (environment_id, name) DO UPDATE
SET version = EXCLUDED.version,
    nonce = EXCLUDED.nonce,
    ciphertext = EXCLUDED.ciphertext,
    updated_by_audit_id = EXCLUDED.updated_by_audit_id,
    updated_at = NOW()
WHERE secrets.resource_id = EXCLUDED.resource_id;

-- name: DeleteBucketSecretsExcept :exec
-- Deletes the keys a bucket owns in the environment except the names in keep and those a live
-- placement's secret_env still reads, so its next sync still renders.
-- It finds a reading placement by the text of varref.Ref.String, "secrets.<name> }}";
-- TestSecretRefEndsWithTheNameTheBucketKeyCleanupMatches pins that format.
DELETE FROM secrets s
WHERE s.environment_id = sqlc.arg(environment_id) AND s.resource_id = sqlc.arg(resource_id)
  AND s.name <> ALL(sqlc.arg(keep)::text[])
  AND NOT EXISTS (
      SELECT 1 FROM placements p
      WHERE p.environment_id = s.environment_id AND NOT p.desired_deleted
        AND strpos(p.secret_env::text, 'secrets.' || s.name || ' }}') > 0
  );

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
WHERE s.environment_id = $1
ORDER BY s.name;

-- name: CountSecrets :one
SELECT COUNT(*) FROM secrets WHERE environment_id = $1;

-- name: ListSecretCiphertexts :many
SELECT name, version, nonce, ciphertext, format_version
FROM secrets
WHERE environment_id = $1 AND name = ANY(sqlc.arg(names)::text[])
ORDER BY name;

-- name: SecretsChangedSince :one
SELECT EXISTS (
    SELECT 1 FROM secrets
    WHERE environment_id = $1 AND name = ANY(sqlc.arg(names)::text[]) AND updated_at > sqlc.arg(since)::timestamptz
);

-- name: UpsertSecrets :exec
INSERT INTO secrets (environment_id, name, version, nonce, ciphertext, format_version,
                     created_by_audit_id, updated_by_audit_id, updated_at)
SELECT sqlc.arg(environment_id),
       unnest(sqlc.arg(names)::text[]),
       unnest(sqlc.arg(versions)::int[]),
       unnest(sqlc.arg(nonces)::bytea[]),
       unnest(sqlc.arg(ciphertexts)::bytea[]),
       unnest(sqlc.arg(format_versions)::smallint[]),
       sqlc.arg(audit_id),
       sqlc.arg(audit_id),
       clock_timestamp()
ON CONFLICT (environment_id, name) DO UPDATE
SET version = EXCLUDED.version,
    nonce = EXCLUDED.nonce,
    ciphertext = EXCLUDED.ciphertext,
    format_version = EXCLUDED.format_version,
    updated_by_audit_id = EXCLUDED.updated_by_audit_id,
    updated_at = clock_timestamp();

-- name: DeleteSecrets :many
DELETE FROM secrets
WHERE environment_id = $1 AND name = ANY(sqlc.arg(names)::text[])
RETURNING name;

-- name: ListPlacementSecretEnvs :many
SELECT id, secret_env
FROM placements
WHERE environment_id = $1 AND NOT desired_deleted AND secret_env <> '{}'::jsonb
ORDER BY id;

-- name: ListEnvironmentSecretCiphertexts :many
SELECT name, version, nonce, ciphertext, format_version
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
-- deployment there that was not canceled, and its domain there.
SELECT r.id, r.slug, r.type,
       d.spec AS deployment_spec,
       d.secret_env AS secret_env,
       dom.domain AS domain
FROM resources r
LEFT JOIN LATERAL (
    SELECT dd.spec, dd.secret_env FROM deployments dd
    WHERE dd.resource_id = r.id AND dd.environment_id = sqlc.arg(environment_id) AND dd.status <> 'canceled'
    ORDER BY dd.created_at DESC, dd.id DESC
    LIMIT 1
) d ON true
LEFT JOIN resource_domains dom
    ON dom.resource_id = r.id AND dom.environment_id = sqlc.arg(environment_id)
WHERE r.workspace_id = sqlc.arg(workspace_id)
ORDER BY r.slug;

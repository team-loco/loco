-- name: CreateResourceDomain :one
INSERT INTO resource_domains (
    resource_id,
    environment_id,
    domain,
    domain_source,
    subdomain_label,
    app_domain
)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id;

-- name: CheckDomainAvailability :one
SELECT NOT EXISTS(
    SELECT 1 FROM resource_domains
    WHERE domain = $1
) as is_available;

-- name: GetResourceEnvironmentDomain :one
SELECT domain
FROM resource_domains
WHERE resource_id = $1 AND environment_id = $2;

-- name: LockResourceDomain :one
SELECT * FROM resource_domains WHERE id = $1 FOR UPDATE;

-- name: GetResourceDomainByID :one
SELECT 
    rd.id,
    rd.resource_id,
    rd.environment_id,
    rd.domain,
    rd.domain_source,
    rd.subdomain_label,
    rd.app_domain,
    rd.created_at,
    rd.updated_at
FROM resource_domains rd
WHERE rd.id = $1;

-- name: ListResourceDomains :many
SELECT 
    rd.id,
    rd.resource_id,
    rd.environment_id,
    rd.domain,
    rd.domain_source,
    rd.subdomain_label,
    rd.app_domain,
    rd.created_at,
    rd.updated_at
FROM resource_domains rd
WHERE rd.resource_id = $1
ORDER BY rd.created_at ASC;

-- name: ListResourceDomainsForResources :many
-- bucket_hostname is the hostname of the store that holds a bucket, or '' without one.
SELECT sqlc.embed(rd),
    COALESCE((
        SELECT h.hostname FROM bucket_hostnames h
        WHERE h.resource_id = rd.resource_id AND h.environment_id = rd.environment_id
    ), '')::text AS bucket_hostname
FROM resource_domains rd
WHERE rd.resource_id = ANY(sqlc.arg(resource_ids)::uuid[])
ORDER BY rd.resource_id, rd.created_at ASC;

-- name: ListEnvironmentResourceDomains :many
SELECT
    rd.id,
    rd.resource_id,
    rd.environment_id,
    rd.domain,
    rd.domain_source,
    rd.subdomain_label,
    rd.app_domain,
    rd.created_at,
    rd.updated_at
FROM resource_domains rd
WHERE rd.resource_id = ANY(sqlc.arg(resource_ids)::uuid[]) AND rd.environment_id = sqlc.arg(environment_id)
ORDER BY rd.resource_id, rd.created_at ASC;

-- name: UpdateResourceDomain :one
UPDATE resource_domains
SET domain = $2,
    subdomain_label = sqlc.narg('subdomain_label'),
    app_domain = sqlc.narg('app_domain'),
    updated_at = NOW()
WHERE id = $1
RETURNING id;

-- name: DeleteResourceDomain :exec
DELETE FROM resource_domains WHERE id = $1;

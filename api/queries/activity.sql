-- Activity queries: the deployments, builds and job runs of one workspace environment.
-- Each branch filters on its kind's own statuses; an empty status list keeps every status, and a
-- branch whose kind is not in kinds reads nothing. The environment must belong to the workspace, and
-- every resource with events in an environment belongs to that workspace, so the resource join only
-- checks grants. A filter on the resource's workspace makes the planner expect few of the
-- environment's events and sort all of them. A workspace grant compares the parameter, so the planner
-- resolves it and walks the environment's index.

-- name: ListActivity :many
-- Each branch takes its newest page_size events from its environment index before the outer sort
-- merges them. A deployment's status, which reads its regions, is computed only under a status filter.
SELECT events.kind::text AS kind, events.id::uuid AS id, events.at::timestamptz AS at FROM (
  (SELECT 'deployment' AS kind, d.id, d.created_at AS at
   FROM deployments d
   JOIN resources r ON r.id = d.resource_id
   JOIN workspaces w ON w.id = r.workspace_id
   WHERE 'deployment' = ANY(sqlc.arg('kinds')::text[])
     AND d.environment_id = sqlc.arg('environment_id') AND EXISTS (
       SELECT 1 FROM environments e WHERE e.id = sqlc.arg('environment_id') AND e.workspace_id = sqlc.arg('workspace_id'))
     AND (sqlc.arg('system_read')::bool
          OR w.org_id = ANY(sqlc.arg('organization_ids')::uuid[])
          OR sqlc.arg('workspace_id')::uuid = ANY(sqlc.arg('workspace_ids')::uuid[])
          OR r.id = ANY(sqlc.arg('resource_ids')::uuid[]))
     AND d.created_at >= sqlc.arg('since') AND d.created_at < sqlc.arg('until')
     AND (COALESCE(cardinality(sqlc.arg('deployment_statuses')::text[]), 0) = 0
          OR d.status::text = ANY(sqlc.arg('deployment_statuses')::text[]))
     AND (sqlc.narg('page_at')::timestamptz IS NULL
          OR (d.created_at, d.id) < (sqlc.narg('page_at')::timestamptz, sqlc.narg('page_id')::uuid))
   ORDER BY d.created_at DESC, d.id DESC
   LIMIT sqlc.arg('page_size'))
  UNION ALL
  (SELECT 'build', b.id, b.created_at
   FROM builds b
   JOIN resources r ON r.id = b.resource_id
   JOIN workspaces w ON w.id = r.workspace_id
   WHERE 'build' = ANY(sqlc.arg('kinds')::text[])
     AND b.origin_environment_id = sqlc.arg('environment_id') AND EXISTS (
       SELECT 1 FROM environments e WHERE e.id = sqlc.arg('environment_id') AND e.workspace_id = sqlc.arg('workspace_id'))
     AND (sqlc.arg('system_read')::bool
          OR w.org_id = ANY(sqlc.arg('organization_ids')::uuid[])
          OR sqlc.arg('workspace_id')::uuid = ANY(sqlc.arg('workspace_ids')::uuid[])
          OR r.id = ANY(sqlc.arg('resource_ids')::uuid[]))
     AND b.created_at >= sqlc.arg('since') AND b.created_at < sqlc.arg('until')
     AND (COALESCE(cardinality(sqlc.arg('build_statuses')::text[]), 0) = 0
          OR b.status::text = ANY(sqlc.arg('build_statuses')::text[]))
     AND (sqlc.narg('page_at')::timestamptz IS NULL
          OR (b.created_at, b.id) < (sqlc.narg('page_at')::timestamptz, sqlc.narg('page_id')::uuid))
   ORDER BY b.created_at DESC, b.id DESC
   LIMIT sqlc.arg('page_size'))
  UNION ALL
  (SELECT 'job_run', jr.id, jr.scheduled_at
   FROM job_runs jr
   JOIN resources r ON r.id = jr.resource_id
   JOIN workspaces w ON w.id = r.workspace_id
   WHERE 'job_run' = ANY(sqlc.arg('kinds')::text[])
     AND jr.environment_id = sqlc.arg('environment_id') AND EXISTS (
       SELECT 1 FROM environments e WHERE e.id = sqlc.arg('environment_id') AND e.workspace_id = sqlc.arg('workspace_id'))
     AND (sqlc.arg('system_read')::bool
          OR w.org_id = ANY(sqlc.arg('organization_ids')::uuid[])
          OR sqlc.arg('workspace_id')::uuid = ANY(sqlc.arg('workspace_ids')::uuid[])
          OR r.id = ANY(sqlc.arg('resource_ids')::uuid[]))
     AND jr.scheduled_at >= sqlc.arg('since') AND jr.scheduled_at < sqlc.arg('until')
     AND (COALESCE(cardinality(sqlc.arg('run_outcomes')::text[]), 0) = 0
          OR jr.outcome::text = ANY(sqlc.arg('run_outcomes')::text[]))
     AND (sqlc.narg('page_at')::timestamptz IS NULL
          OR (jr.scheduled_at, jr.id) < (sqlc.narg('page_at')::timestamptz, sqlc.narg('page_id')::uuid))
   ORDER BY jr.scheduled_at DESC, jr.id DESC
   LIMIT sqlc.arg('page_size'))
) events
ORDER BY events.at DESC, events.id DESC
LIMIT sqlc.arg('page_size');

-- name: CountActivity :one
SELECT COUNT(*) FROM (
  (SELECT 1
   FROM deployments d
   JOIN resources r ON r.id = d.resource_id
   JOIN workspaces w ON w.id = r.workspace_id
   WHERE 'deployment' = ANY(sqlc.arg('kinds')::text[])
     AND d.environment_id = sqlc.arg('environment_id') AND EXISTS (
       SELECT 1 FROM environments e WHERE e.id = sqlc.arg('environment_id') AND e.workspace_id = sqlc.arg('workspace_id'))
     AND (sqlc.arg('system_read')::bool
          OR w.org_id = ANY(sqlc.arg('organization_ids')::uuid[])
          OR sqlc.arg('workspace_id')::uuid = ANY(sqlc.arg('workspace_ids')::uuid[])
          OR r.id = ANY(sqlc.arg('resource_ids')::uuid[]))
     AND d.created_at >= sqlc.arg('since') AND d.created_at < sqlc.arg('until')
     AND (COALESCE(cardinality(sqlc.arg('deployment_statuses')::text[]), 0) = 0
          OR d.status::text = ANY(sqlc.arg('deployment_statuses')::text[]))
   LIMIT sqlc.arg('row_limit'))
  UNION ALL
  (SELECT 1
   FROM builds b
   JOIN resources r ON r.id = b.resource_id
   JOIN workspaces w ON w.id = r.workspace_id
   WHERE 'build' = ANY(sqlc.arg('kinds')::text[])
     AND b.origin_environment_id = sqlc.arg('environment_id') AND EXISTS (
       SELECT 1 FROM environments e WHERE e.id = sqlc.arg('environment_id') AND e.workspace_id = sqlc.arg('workspace_id'))
     AND (sqlc.arg('system_read')::bool
          OR w.org_id = ANY(sqlc.arg('organization_ids')::uuid[])
          OR sqlc.arg('workspace_id')::uuid = ANY(sqlc.arg('workspace_ids')::uuid[])
          OR r.id = ANY(sqlc.arg('resource_ids')::uuid[]))
     AND b.created_at >= sqlc.arg('since') AND b.created_at < sqlc.arg('until')
     AND (COALESCE(cardinality(sqlc.arg('build_statuses')::text[]), 0) = 0
          OR b.status::text = ANY(sqlc.arg('build_statuses')::text[]))
   LIMIT sqlc.arg('row_limit'))
  UNION ALL
  (SELECT 1
   FROM job_runs jr
   JOIN resources r ON r.id = jr.resource_id
   JOIN workspaces w ON w.id = r.workspace_id
   WHERE 'job_run' = ANY(sqlc.arg('kinds')::text[])
     AND jr.environment_id = sqlc.arg('environment_id') AND EXISTS (
       SELECT 1 FROM environments e WHERE e.id = sqlc.arg('environment_id') AND e.workspace_id = sqlc.arg('workspace_id'))
     AND (sqlc.arg('system_read')::bool
          OR w.org_id = ANY(sqlc.arg('organization_ids')::uuid[])
          OR sqlc.arg('workspace_id')::uuid = ANY(sqlc.arg('workspace_ids')::uuid[])
          OR r.id = ANY(sqlc.arg('resource_ids')::uuid[]))
     AND jr.scheduled_at >= sqlc.arg('since') AND jr.scheduled_at < sqlc.arg('until')
     AND (COALESCE(cardinality(sqlc.arg('run_outcomes')::text[]), 0) = 0
          OR jr.outcome::text = ANY(sqlc.arg('run_outcomes')::text[]))
   LIMIT sqlc.arg('row_limit'))
  LIMIT sqlc.arg('row_limit')
) capped;

-- name: QueryActivityBuckets :many
-- Splits [since, until) into bucket_count equal buckets by event time, in exact numeric arithmetic,
-- and counts each kind's events per status. Missed runs started nothing and are not counted.
SELECT events.kind::text AS kind, events.status::text AS status,
       div(EXTRACT(EPOCH FROM events.at - sqlc.arg('since')::timestamptz) * sqlc.arg('bucket_count')::int,
           EXTRACT(EPOCH FROM sqlc.arg('until')::timestamptz - sqlc.arg('since')::timestamptz))::int AS bucket,
       COUNT(*)::int AS count
FROM (
  SELECT 'deployment' AS kind, d.status::text AS status, d.created_at AS at
  FROM deployments d
  JOIN resources r ON r.id = d.resource_id
  JOIN workspaces w ON w.id = r.workspace_id
  WHERE 'deployment' = ANY(sqlc.arg('kinds')::text[])
    AND d.environment_id = sqlc.arg('environment_id') AND EXISTS (
       SELECT 1 FROM environments e WHERE e.id = sqlc.arg('environment_id') AND e.workspace_id = sqlc.arg('workspace_id'))
    AND (sqlc.arg('system_read')::bool
         OR w.org_id = ANY(sqlc.arg('organization_ids')::uuid[])
         OR sqlc.arg('workspace_id')::uuid = ANY(sqlc.arg('workspace_ids')::uuid[])
         OR r.id = ANY(sqlc.arg('resource_ids')::uuid[]))
    AND d.created_at >= sqlc.arg('since') AND d.created_at < sqlc.arg('until')
  UNION ALL
  SELECT 'build', b.status::text, b.created_at
  FROM builds b
  JOIN resources r ON r.id = b.resource_id
  JOIN workspaces w ON w.id = r.workspace_id
  WHERE 'build' = ANY(sqlc.arg('kinds')::text[])
    AND b.origin_environment_id = sqlc.arg('environment_id') AND EXISTS (
       SELECT 1 FROM environments e WHERE e.id = sqlc.arg('environment_id') AND e.workspace_id = sqlc.arg('workspace_id'))
    AND (sqlc.arg('system_read')::bool
         OR w.org_id = ANY(sqlc.arg('organization_ids')::uuid[])
         OR sqlc.arg('workspace_id')::uuid = ANY(sqlc.arg('workspace_ids')::uuid[])
         OR r.id = ANY(sqlc.arg('resource_ids')::uuid[]))
    AND b.created_at >= sqlc.arg('since') AND b.created_at < sqlc.arg('until')
  UNION ALL
  SELECT 'job_run', jr.outcome::text, jr.scheduled_at
  FROM job_runs jr
  JOIN resources r ON r.id = jr.resource_id
  JOIN workspaces w ON w.id = r.workspace_id
  WHERE 'job_run' = ANY(sqlc.arg('kinds')::text[])
    AND jr.environment_id = sqlc.arg('environment_id') AND EXISTS (
       SELECT 1 FROM environments e WHERE e.id = sqlc.arg('environment_id') AND e.workspace_id = sqlc.arg('workspace_id'))
    AND (sqlc.arg('system_read')::bool
         OR w.org_id = ANY(sqlc.arg('organization_ids')::uuid[])
         OR sqlc.arg('workspace_id')::uuid = ANY(sqlc.arg('workspace_ids')::uuid[])
         OR r.id = ANY(sqlc.arg('resource_ids')::uuid[]))
    AND jr.scheduled_at >= sqlc.arg('since') AND jr.scheduled_at < sqlc.arg('until')
    AND jr.outcome <> 'missed'
) events
GROUP BY 1, 2, 3
ORDER BY 3, 1, 2;

-- name: ListDeploymentViewsByID :many
SELECT sqlc.embed(d), r.type AS resource_type, r.name AS resource_name,
       rb.principal AS requested_by,
       cb.principal AS canceled_by,
       COALESCE(b.git_commit_message, '')::text AS commit_message
FROM deployments d
JOIN resources r ON r.id = d.resource_id
JOIN audit_principals rb ON rb.id = d.requested_by_audit_id
LEFT JOIN audit_principals cb ON cb.id = d.canceled_by_audit_id
LEFT JOIN builds b ON b.id = d.build_id
WHERE d.id = ANY(sqlc.arg('ids')::uuid[]);

-- name: ListBuildsByID :many
SELECT * FROM builds WHERE id = ANY(sqlc.arg('ids')::uuid[]);

-- name: GetDatabaseStats :one
SELECT pg_database_size(current_database())::bigint AS size_bytes,
       (SELECT count(*) FROM pg_catalog.pg_stat_activity WHERE backend_type = 'client backend')::bigint AS connections,
       current_setting('max_connections')::bigint AS max_connections;

-- name: GetDatabaseStats :one
SELECT pg_database_size(current_database())::bigint AS size_bytes,
       (SELECT sum(numbackends) FROM pg_catalog.pg_stat_database)::bigint AS connections,
       (current_setting('max_connections')::int - current_setting('superuser_reserved_connections')::int
           - current_setting('reserved_connections')::int)::bigint AS client_connection_limit;

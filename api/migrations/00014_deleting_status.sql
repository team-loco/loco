-- +goose Up
-- +goose StatementBegin
-- An environment's status from its regions' statuses; NULL for no statuses or one that is not a region status.
CREATE OR REPLACE FUNCTION environment_status (statuses TEXT[]) RETURNS TEXT LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE
        WHEN cardinality(statuses) = 0 OR NOT statuses <@ ARRAY[
            'RESOURCE_STATUS_HEALTHY', 'RESOURCE_STATUS_DEGRADED', 'RESOURCE_STATUS_UNAVAILABLE',
            'RESOURCE_STATUS_DEPLOYING', 'RESOURCE_STATUS_UNKNOWN', 'RESOURCE_STATUS_PAUSED',
            'RESOURCE_STATUS_DELETING'] THEN NULL
        WHEN statuses[1] = ALL(statuses) THEN statuses[1]
        WHEN statuses && ARRAY['RESOURCE_STATUS_UNAVAILABLE', 'RESOURCE_STATUS_DEGRADED'] THEN 'RESOURCE_STATUS_DEGRADED'
        WHEN 'RESOURCE_STATUS_UNKNOWN' = ANY(statuses) THEN 'RESOURCE_STATUS_UNKNOWN'
        WHEN statuses <@ ARRAY['RESOURCE_STATUS_HEALTHY', 'RESOURCE_STATUS_PAUSED'] THEN 'RESOURCE_STATUS_PAUSED'
        ELSE 'RESOURCE_STATUS_DEPLOYING'
    END
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- An environment's status from its regions' statuses; NULL for no statuses or one that is not a region status.
CREATE OR REPLACE FUNCTION environment_status (statuses TEXT[]) RETURNS TEXT LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE
        WHEN cardinality(statuses) = 0 OR NOT statuses <@ ARRAY[
            'RESOURCE_STATUS_HEALTHY', 'RESOURCE_STATUS_DEGRADED', 'RESOURCE_STATUS_UNAVAILABLE',
            'RESOURCE_STATUS_DEPLOYING', 'RESOURCE_STATUS_UNKNOWN', 'RESOURCE_STATUS_PAUSED'] THEN NULL
        WHEN statuses[1] = ALL(statuses) THEN statuses[1]
        WHEN statuses && ARRAY['RESOURCE_STATUS_UNAVAILABLE', 'RESOURCE_STATUS_DEGRADED'] THEN 'RESOURCE_STATUS_DEGRADED'
        WHEN 'RESOURCE_STATUS_UNKNOWN' = ANY(statuses) THEN 'RESOURCE_STATUS_UNKNOWN'
        WHEN statuses <@ ARRAY['RESOURCE_STATUS_HEALTHY', 'RESOURCE_STATUS_PAUSED'] THEN 'RESOURCE_STATUS_PAUSED'
        ELSE 'RESOURCE_STATUS_DEPLOYING'
    END
$$;
-- +goose StatementEnd

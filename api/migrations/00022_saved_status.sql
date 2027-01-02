-- +goose Up
-- The desired revision and the agent's fingerprint of the status that was saved last. An inventory with another
-- fingerprint, or a placement at another revision, makes the API ask the agent for the status; so does NULL.
ALTER TABLE placements ADD COLUMN saved_status TEXT;

-- +goose Down
ALTER TABLE placements DROP COLUMN saved_status;

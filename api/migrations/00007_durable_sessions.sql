-- +goose Up
ALTER TABLE session_tokens SET LOGGED;
ALTER TABLE used_session_refresh_tokens SET LOGGED;

-- +goose Down
ALTER TABLE used_session_refresh_tokens SET UNLOGGED;
ALTER TABLE session_tokens SET UNLOGGED;

-- +goose Up
-- What one person chose for how Loco looks: a row for their account, and one per workspace and
-- environment where they changed something. settings holds only what they changed, as the JSON of the
-- scope's preferences message in proto/loco/user/v1/preferences.proto.
CREATE TABLE user_preferences (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    workspace_id UUID REFERENCES workspaces(id) ON DELETE CASCADE,
    environment_id UUID REFERENCES environments(id) ON DELETE CASCADE,
    settings JSONB NOT NULL,
    CHECK (num_nonnulls(workspace_id, environment_id) <= 1),
    UNIQUE NULLS NOT DISTINCT (user_id, workspace_id, environment_id)
);

CREATE INDEX user_preferences_workspace_idx ON user_preferences (workspace_id) WHERE workspace_id IS NOT NULL;
CREATE INDEX user_preferences_environment_idx ON user_preferences (environment_id) WHERE environment_id IS NOT NULL;

-- +goose Down
DROP TABLE IF EXISTS user_preferences;

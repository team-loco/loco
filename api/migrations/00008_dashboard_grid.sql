-- +goose Up
-- A widget is stored by its place and size on a grid; a layout without them cannot be drawn.
UPDATE user_preferences SET settings = settings - 'dashboard' WHERE settings ? 'dashboard';

-- +goose Down
UPDATE user_preferences SET settings = settings - 'dashboard' WHERE settings ? 'dashboard';

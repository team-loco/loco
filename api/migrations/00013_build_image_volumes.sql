-- +goose Up
-- The folders the image declares with VOLUME: empty when it declares none, NULL when the builder did not
-- report them.
ALTER TABLE builds ADD COLUMN image_volumes TEXT[];

-- +goose Down
ALTER TABLE builds DROP COLUMN image_volumes;

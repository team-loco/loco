-- +goose Up
-- Where the Internet's box is on an environment's service map. It has no row while the map places it.
CREATE TABLE service_map_internet (
    environment_id UUID PRIMARY KEY REFERENCES environments (id) ON DELETE CASCADE,
    x INT NOT NULL,
    y INT NOT NULL
);

-- +goose Down
DROP TABLE service_map_internet;

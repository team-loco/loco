-- +goose Up
CREATE TYPE service_map_icon AS ENUM (
    'service',
    'web',
    'api',
    'worker',
    'proxy',
    'gateway',
    'auth',
    'search'
);

-- What is saved about a resource's box on an environment's service map. The first save that moves a
-- box stores a place for every box. x and y are the top left corner, NULL for a box the map places;
-- icon is NULL while the resource's type decides it. A cleared box without an icon has neither.
CREATE TABLE service_map_boxes (
    environment_id UUID NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    resource_id UUID NOT NULL REFERENCES resources (id) ON DELETE CASCADE,
    x INT,
    y INT,
    icon service_map_icon,
    PRIMARY KEY (environment_id, resource_id),
    CHECK (num_nonnulls(x, y) <> 1)
);

CREATE INDEX service_map_boxes_resource_idx ON service_map_boxes (resource_id);

-- +goose Down
DROP TABLE service_map_boxes;
DROP TYPE service_map_icon;

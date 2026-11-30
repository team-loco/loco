-- +goose NO TRANSACTION
-- +goose Up
-- A lightweight delete on a table with projections fails unless the table rebuilds or drops them.
ALTER TABLE ${DATABASE}.otel_metrics_gauge MODIFY SETTING lightweight_mutation_projection_mode = 'rebuild';

-- +goose Down
ALTER TABLE ${DATABASE}.otel_metrics_gauge RESET SETTING lightweight_mutation_projection_mode;

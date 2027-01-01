package migrations

import (
	"context"
	"embed"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"
)

// riverLockKey serializes River's migrations across API replicas starting together.
const riverLockKey = 8_412_093_517

// Files holds the schema migrations goose applies in version order.
//
//go:embed *.sql
var Files embed.FS

func Up(ctx context.Context, databaseURL string) error {
	cfg, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	// Migrations must not inherit the role's ordinary timeouts.
	cfg.RuntimeParams["statement_timeout"] = "0"
	cfg.RuntimeParams["transaction_timeout"] = "0"
	db := stdlib.OpenDB(*cfg)
	defer db.Close()

	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return fmt.Errorf("create migration lock: %w", err)
	}

	provider, err := goose.NewProvider(goose.DialectPostgres, db, Files, goose.WithSessionLocker(locker))
	if err != nil {
		return fmt.Errorf("load migrations: %w", err)
	}

	results, err := provider.Up(ctx)
	if err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	for _, result := range results {
		slog.InfoContext(
			ctx,
			"applied migration",
			"version", result.Source.Version,
			"file", result.Source.Path,
			"duration", result.Duration,
		)
	}
	return nil
}

// RiverMigrator runs River's migrations over pool; a nil pool only lists them.
func RiverMigrator(pool *pgxpool.Pool) (*rivermigrate.Migrator[pgx.Tx], error) {
	migrator, err := rivermigrate.New(riverpgxv5.New(pool), nil)
	if err != nil {
		return nil, fmt.Errorf("load river migrations: %w", err)
	}
	return migrator, nil
}

// UpRiver applies River's job queue migrations over pool while one of its connections holds an
// advisory lock, so replicas starting together migrate one at a time.
func UpRiver(ctx context.Context, pool *pgxpool.Pool) error {
	migrator, err := RiverMigrator(pool)
	if err != nil {
		return err
	}
	holder, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer holder.Release()
	if _, err = holder.Exec(ctx, "SELECT pg_advisory_lock($1)", riverLockKey); err != nil {
		return fmt.Errorf("lock river migrations: %w", err)
	}
	result, migrateErr := migrator.Migrate(ctx, rivermigrate.DirectionUp, nil)
	_, unlockErr := holder.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", riverLockKey)
	if migrateErr != nil {
		return fmt.Errorf("apply river migrations: %w", migrateErr)
	}
	if unlockErr != nil {
		return fmt.Errorf("unlock river migrations: %w", unlockErr)
	}
	for _, version := range result.Versions {
		slog.InfoContext(ctx, "applied river migration", "version", version.Version, "name", version.Name)
	}
	return nil
}

package sweepers

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/tracing"
	"github.com/team-loco/loco/internal/otelsetup"
)

const (
	// placementWindowKeep must exceed any ingest lateness the observability proxy allows.
	placementWindowKeep      = 24 * time.Hour
	placementWindowSweepSpan = "placement_window.sweep"
	windowsDeletedAttr       = "loco.sweep.placement_windows_deleted"
)

// PlacementWindowSweeper deletes placement windows closed longer ago than placementWindowKeep.
type PlacementWindowSweeper struct {
	db *pgxpool.Pool
}

func NewPlacementWindowSweeper(db *pgxpool.Pool) *PlacementWindowSweeper {
	return &PlacementWindowSweeper{db: db}
}

// Run sweeps once in a span and logs what it deleted.
func (s *PlacementWindowSweeper) Run(ctx context.Context) error {
	ctx, span := tracing.Start(ctx, placementWindowSweepSpan)
	deleted, err := s.Sweep(ctx)
	span.SetAttributes(attribute.Int64(windowsDeletedAttr, deleted))
	otelsetup.EndSpan(span, err)
	if deleted > 0 {
		slog.InfoContext(ctx, "placement window sweep finished", "deleted", deleted)
	}
	return err
}

// Sweep deletes the expired placement windows and returns how many.
func (s *PlacementWindowSweeper) Sweep(ctx context.Context) (int64, error) {
	deleted, err := genDb.New(s.db).DeleteExpiredPlacementWindows(ctx, time.Now().Add(-placementWindowKeep))
	if err != nil {
		return deleted, fmt.Errorf("delete expired placement windows: %w", err)
	}
	return deleted, nil
}

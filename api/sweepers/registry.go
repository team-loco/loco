package sweepers

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/tracing"
	"github.com/team-loco/loco/internal/otelsetup"
)

const (
	registrySweepSpan      = "registry.sweep"
	credentialsDeletedAttr = "loco.sweep.registry_credentials_deleted"
)

// RegistrySweeper deletes expired pull credentials and build credentials whose build stopped running.
type RegistrySweeper struct {
	db *pgxpool.Pool
}

func NewRegistrySweeper(db *pgxpool.Pool) *RegistrySweeper {
	return &RegistrySweeper{db: db}
}

// Run sweeps once in a span and logs what it deleted.
func (s *RegistrySweeper) Run(ctx context.Context) error {
	ctx, span := tracing.Start(ctx, registrySweepSpan)
	deleted, err := s.Sweep(ctx)
	span.SetAttributes(attribute.Int64(credentialsDeletedAttr, deleted))
	otelsetup.EndSpan(span, err)
	if deleted > 0 {
		slog.InfoContext(ctx, "registry credential sweep finished", "deleted", deleted)
	}
	return err
}

// Sweep deletes the dead credentials and returns how many.
func (s *RegistrySweeper) Sweep(ctx context.Context) (int64, error) {
	queries := genDb.New(s.db)
	expired, err := queries.DeleteExpiredPullRegistryCredentials(ctx)
	if err != nil {
		return expired, fmt.Errorf("delete expired pull registry credentials: %w", err)
	}
	stopped, err := queries.DeleteStoppedBuildRegistryCredentials(ctx)
	if err != nil {
		return expired + stopped, fmt.Errorf("delete stopped build registry credentials: %w", err)
	}
	return expired + stopped, nil
}

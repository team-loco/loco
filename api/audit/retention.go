package audit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/tracing"
	"github.com/team-loco/loco/internal/tracespan"
	"go.opentelemetry.io/otel/attribute"
)

const (
	retentionSpan    = "audit.retention"
	deletedAttribute = "loco.audit.deleted"
	retentionBatch   = 1000
)

// DeleteExpired deletes audit records, closed invitations and ended system elevations past retention. A failure
// of one leaves the others to run.
func DeleteExpired(ctx context.Context, q genDb.Querier, keep time.Duration) error {
	cutoff := time.Now().Add(-keep)
	return errors.Join(
		deleteRecords(ctx, q, cutoff),
		deleteInvitations(ctx, q, cutoff),
		deleteElevations(ctx, q, cutoff),
	)
}

// deleteRecords removes records older than cutoff that no foreign key references; a referenced record stays.
func deleteRecords(ctx context.Context, q genDb.Querier, cutoff time.Time) error {
	ctx, span := tracing.Start(ctx, retentionSpan)
	var deleted, after int64
	var err error
	for {
		var result []int64
		result, err = q.ExpireAuditRecords(ctx, genDb.ExpireAuditRecordsParams{
			Cutoff:    cutoff,
			AfterSeq:  after,
			BatchSize: retentionBatch,
		})
		if err != nil {
			break
		}
		deleted += result[1]
		if result[0] == after {
			break
		}
		after = result[0]
	}
	span.SetAttributes(attribute.Int64(deletedAttribute, deleted))
	tracespan.End(span, err)
	if err != nil {
		return fmt.Errorf("delete expired audit records: %w", err)
	}
	if deleted > 0 {
		slog.InfoContext(ctx, "deleted expired audit records", "count", deleted)
	}
	return nil
}

func deleteInvitations(ctx context.Context, q genDb.Querier, cutoff time.Time) error {
	var deleted int64
	for {
		batch, err := q.DeleteInvitationsClosedBefore(ctx, genDb.DeleteInvitationsClosedBeforeParams{
			Cutoff:    cutoff,
			BatchSize: retentionBatch,
		})
		if err != nil {
			return fmt.Errorf("delete closed invitations: %w", err)
		}
		deleted += batch
		if batch < retentionBatch {
			break
		}
	}
	if deleted > 0 {
		slog.InfoContext(ctx, "deleted closed invitations", "count", deleted)
	}
	return nil
}

// deleteElevations deletes each elevation's reaches with it.
func deleteElevations(ctx context.Context, q genDb.Querier, cutoff time.Time) error {
	deleted, err := q.DeleteSystemElevationsEndedBefore(ctx, cutoff)
	if err != nil {
		return fmt.Errorf("delete ended system elevations: %w", err)
	}
	if deleted > 0 {
		slog.InfoContext(ctx, "deleted ended system elevations", "count", deleted)
	}
	return nil
}

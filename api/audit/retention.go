package audit

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/tracing"
	"github.com/team-loco/loco/internal/tracespan"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

const (
	retentionSpan               = "audit.retention"
	deletedAttribute            = "loco.audit.deleted"
	invitationsDeletedAttribute = "loco.audit.invitations_deleted"
	elevationsDeletedAttribute  = "loco.audit.elevations_deleted"
	retentionBatch              = 1000
)

// DeleteExpired deletes what is past retention: audit records no foreign key references, closed invitations
// and ended system elevations with their reaches.
func DeleteExpired(ctx context.Context, q genDb.Querier, keep time.Duration) error {
	ctx, span := tracing.Start(ctx, retentionSpan)
	err := deleteBefore(ctx, q, time.Now().Add(-keep))
	tracespan.End(span, err)
	return err
}

func deleteBefore(ctx context.Context, q genDb.Querier, cutoff time.Time) error {
	for _, expired := range []struct {
		rows, attribute string
		delete          func() (int64, error)
	}{
		{"audit records", deletedAttribute, func() (int64, error) {
			return deleteRecords(ctx, q, cutoff)
		}},
		{"closed invitations", invitationsDeletedAttribute, func() (int64, error) {
			return deleteBatches(func() (int64, error) {
				return q.DeleteInvitationsClosedBefore(ctx, genDb.DeleteInvitationsClosedBeforeParams{
					Cutoff: cutoff, BatchSize: retentionBatch,
				})
			})
		}},
		{"system elevations", elevationsDeletedAttribute, func() (int64, error) {
			return deleteBatches(func() (int64, error) {
				return q.DeleteSystemElevationsEndedBefore(ctx, genDb.DeleteSystemElevationsEndedBeforeParams{
					Cutoff: cutoff, BatchSize: retentionBatch,
				})
			})
		}},
	} {
		deleted, err := expired.delete()
		trace.SpanFromContext(ctx).SetAttributes(attribute.Int64(expired.attribute, deleted))
		if err != nil {
			return fmt.Errorf("delete expired %s: %w", expired.rows, err)
		}
		if deleted > 0 {
			slog.InfoContext(ctx, "deleted expired "+expired.rows, "count", deleted)
		}
	}
	return nil
}

// deleteRecords steps over the expired records a foreign key references.
func deleteRecords(ctx context.Context, q genDb.Querier, cutoff time.Time) (int64, error) {
	var deleted, after int64
	for {
		result, err := q.ExpireAuditRecords(ctx, genDb.ExpireAuditRecordsParams{
			Cutoff:    cutoff,
			AfterSeq:  after,
			BatchSize: retentionBatch,
		})
		if err != nil {
			return deleted, err
		}
		deleted += result[1]
		if result[0] == after {
			return deleted, nil
		}
		after = result[0]
	}
}

// deleteBatches calls deleteBatch until it deletes less than a full batch, and returns the rows deleted.
func deleteBatches(deleteBatch func() (int64, error)) (int64, error) {
	var deleted int64
	for {
		batch, err := deleteBatch()
		deleted += batch
		if err != nil || batch < retentionBatch {
			return deleted, err
		}
	}
}

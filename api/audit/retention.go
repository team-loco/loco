package audit

import (
	"context"
	"log/slog"
	"time"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/tracing"
	"go.opentelemetry.io/otel/attribute"
)

const (
	retentionSpan    = "audit.retention"
	deletedAttribute = "loco.audit.deleted"
	retentionBatch   = 1000
)

// RunRetention deletes audit records older than keep, once at start and then every interval.
func RunRetention(ctx context.Context, q genDb.Querier, keep, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		deleteExpired(ctx, q, keep)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// deleteExpired removes records past retention that no foreign key references; a referenced record stays.
func deleteExpired(ctx context.Context, q genDb.Querier, keep time.Duration) {
	ctx, span := tracing.StartRoot(ctx, retentionSpan)
	cutoff := time.Now().Add(-keep)
	var deleted, after int64
	var err error
	for ctx.Err() == nil {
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
	tracing.End(span, err)
	switch {
	case err != nil && ctx.Err() == nil:
		slog.ErrorContext(ctx, "failed to delete expired audit records", "error", err)
	case deleted > 0:
		slog.InfoContext(ctx, "deleted expired audit records", "count", deleted)
	}
}

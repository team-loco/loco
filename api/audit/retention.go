package audit

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/tracing"
	"github.com/team-loco/loco/internal/otelsetup"
	"go.opentelemetry.io/otel/attribute"
)

const (
	retentionSpan    = "audit.retention"
	deletedAttribute = "loco.audit.deleted"
	retentionBatch   = 1000
)

// DeleteExpired removes records past retention that no foreign key references; a referenced record stays.
func DeleteExpired(ctx context.Context, q genDb.Querier, keep time.Duration) error {
	ctx, span := tracing.Start(ctx, retentionSpan)
	cutoff := time.Now().Add(-keep)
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
	otelsetup.EndSpan(span, err)
	if err != nil {
		return fmt.Errorf("delete expired audit records: %w", err)
	}
	if deleted > 0 {
		slog.InfoContext(ctx, "deleted expired audit records", "count", deleted)
	}
	return nil
}

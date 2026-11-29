package webhooks

import (
	"context"
	"log/slog"
	"time"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/tracing"
	"go.opentelemetry.io/otel/attribute"
)

const (
	// DeliveryRetention is how long a delivery row is kept, whatever became of its event or audit record.
	DeliveryRetention = 30 * 24 * time.Hour

	retentionSpan    = "webhook.retention"
	deletedAttribute = "loco.webhook.deliveries_deleted"
	retentionBatch   = 5000
)

// RunRetention deletes deliveries older than keep, once at start and then every interval.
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

func deleteExpired(ctx context.Context, q genDb.Querier, keep time.Duration) {
	ctx, span := tracing.StartRoot(ctx, retentionSpan)
	cutoff := time.Now().Add(-keep)
	var deleted int64
	var err error
	for ctx.Err() == nil {
		var batch int64
		batch, err = q.DeleteWebhookDeliveriesBefore(ctx, genDb.DeleteWebhookDeliveriesBeforeParams{
			Cutoff:    cutoff,
			BatchSize: retentionBatch,
		})
		deleted += batch
		if err != nil || batch < retentionBatch {
			break
		}
	}
	span.SetAttributes(attribute.Int64(deletedAttribute, deleted))
	tracing.End(span, err)
	switch {
	case err != nil && ctx.Err() == nil:
		slog.ErrorContext(ctx, "failed to delete expired webhook deliveries", "error", err)
	case deleted > 0:
		slog.InfoContext(ctx, "deleted expired webhook deliveries", "count", deleted)
	}
}

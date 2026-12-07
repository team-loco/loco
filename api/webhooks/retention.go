package webhooks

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
	// DeliveryRetention is how long a delivery row is kept, whatever became of its event or audit record.
	DeliveryRetention = 30 * 24 * time.Hour

	retentionSpan    = "webhook.retention"
	deletedAttribute = "loco.webhook.deliveries_deleted"
	retentionBatch   = 5000
)

// DeleteExpired deletes the deliveries created longer than keep ago, in batches.
func DeleteExpired(ctx context.Context, q genDb.Querier, keep time.Duration) error {
	ctx, span := tracing.Start(ctx, retentionSpan)
	cutoff := time.Now().Add(-keep)
	var deleted int64
	var err error
	for {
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
	otelsetup.EndSpan(span, err)
	if err != nil {
		return fmt.Errorf("delete expired webhook deliveries: %w", err)
	}
	if deleted > 0 {
		slog.InfoContext(ctx, "deleted expired webhook deliveries", "count", deleted)
	}
	return nil
}

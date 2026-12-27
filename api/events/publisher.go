package events

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	genDb "github.com/team-loco/loco/api/gen/db"
)

const (
	publishBatchSize = 500
	publishInterval  = time.Second
	// EventsChannel and AuditChannel carry the routing keys of published events and audit records.
	EventsChannel = "events_published"
	AuditChannel  = "audit_published"
)

// RunPublisher assigns durable stream positions until ctx is canceled.
func RunPublisher(ctx context.Context, pool *pgxpool.Pool) {
	ticker := time.NewTicker(publishInterval)
	defer ticker.Stop()
	for {
		if err := Publish(ctx, pool); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "publish events", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Publish assigns consecutive positions to the committed events and audit records, one batch per
// transaction, until none are left, and notifies their streams after each batch.
func Publish(ctx context.Context, pool *pgxpool.Pool) error {
	for {
		published, err := publishBatch(ctx, pool)
		if err != nil {
			return fmt.Errorf("assign event stream positions: %w", err)
		}
		if published < publishBatchSize {
			return nil
		}
	}
}

// publishBatch publishes up to publishBatchSize records and returns how many it published.
func publishBatch(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	var published int64
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := genDb.New(tx)
		before, err := q.LockEventStreamCounter(ctx)
		if err != nil {
			return err
		}
		after, err := q.PublishEvents(
			ctx,
			genDb.PublishEventsParams{Position: before, BatchSize: publishBatchSize},
		)
		if err != nil || after == before {
			return err
		}
		published = after - before
		return q.NotifyPublishedRecords(ctx, genDb.NotifyPublishedRecordsParams{
			EventsChannel: EventsChannel, AuditChannel: AuditChannel, AfterPosition: before,
		})
	})
	return published, err
}

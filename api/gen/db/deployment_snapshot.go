package db

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	snapshotBegin  = "BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY"
	snapshotCommit = "COMMIT"
)

// GetDeploymentSnapshot reads GetDeploymentView and ListDeploymentRegionViews for one deployment from one
// read-only repeatable-read snapshot, sending both and the transaction's BEGIN and COMMIT in one batch.
func GetDeploymentSnapshot(
	ctx context.Context,
	db interface {
		SendBatch(context.Context, *pgx.Batch) pgx.BatchResults
	},
	id uuid.UUID,
) (GetDeploymentViewRow, []ListDeploymentRegionViewsRow, error) {
	ids := []uuid.UUID{id}
	reader := &batchResults{}
	batch := &pgx.Batch{}
	reader.queue(batch, snapshotBegin)
	reader.queue(batch, getDeploymentView, id)
	reader.queue(batch, listDeploymentRegionViews, ids)
	reader.queue(batch, snapshotCommit)
	reader.results = db.SendBatch(ctx, batch)
	defer reader.results.Close()
	var row GetDeploymentViewRow
	if _, err := reader.Exec(ctx, snapshotBegin); err != nil {
		return row, nil, fmt.Errorf("begin: %w", err)
	}
	q := New(reader)
	row, err := q.GetDeploymentView(ctx, id)
	if err != nil {
		return row, nil, err
	}
	regions, err := q.ListDeploymentRegionViews(ctx, ids)
	if err != nil {
		return row, nil, err
	}
	if _, err = reader.Exec(ctx, snapshotCommit); err != nil {
		return row, nil, fmt.Errorf("commit: %w", err)
	}
	return row, regions, nil
}

// batchResults reads the results of a batch in the order its statements were queued, so the generated
// queries scan them. Each read fails unless its SQL is the next statement queued.
type batchResults struct {
	results pgx.BatchResults
	queued  []string
}

// queue queues sql on batch and records it as the next statement to read.
func (b *batchResults) queue(batch *pgx.Batch, sql string, args ...any) {
	batch.Queue(sql, args...)
	b.queued = append(b.queued, sql)
}

// next checks that sql is the next statement queued and moves past it.
func (b *batchResults) next(sql string) error {
	if len(b.queued) == 0 || b.queued[0] != sql {
		return fmt.Errorf("read of %.40q out of the batch's queued order", sql)
	}
	b.queued = b.queued[1:]
	return nil
}

func (b *batchResults) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	if err := b.next(sql); err != nil {
		return pgconn.CommandTag{}, err
	}
	return b.results.Exec()
}

func (b *batchResults) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	if err := b.next(sql); err != nil {
		return nil, err
	}
	return b.results.Query()
}

func (b *batchResults) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	if err := b.next(sql); err != nil {
		return errRow{err}
	}
	return b.results.QueryRow()
}

// errRow is a row whose Scan returns err.
type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

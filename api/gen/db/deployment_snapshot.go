package db

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
	batch := &pgx.Batch{}
	batch.Queue("BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY")
	batch.Queue(getDeploymentView, id)
	batch.Queue(listDeploymentRegionViews, ids)
	batch.Queue("COMMIT")
	results := db.SendBatch(ctx, batch)
	defer results.Close()
	var row GetDeploymentViewRow
	if _, err := results.Exec(); err != nil {
		return row, nil, fmt.Errorf("begin: %w", err)
	}
	q := New(batchResults{results})
	row, err := q.GetDeploymentView(ctx, id)
	if err != nil {
		return row, nil, err
	}
	regions, err := q.ListDeploymentRegionViews(ctx, ids)
	if err != nil {
		return row, nil, err
	}
	if _, err = results.Exec(); err != nil {
		return row, nil, fmt.Errorf("commit: %w", err)
	}
	return row, regions, nil
}

// batchResults reads the results of queued statements in order, so the generated queries scan them; the
// statement and arguments each query passes were queued already.
type batchResults struct{ results pgx.BatchResults }

func (b batchResults) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return b.results.Exec()
}

func (b batchResults) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return b.results.Query()
}

func (b batchResults) QueryRow(context.Context, string, ...any) pgx.Row {
	return b.results.QueryRow()
}

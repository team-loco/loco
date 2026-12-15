package db

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestBatchResultsRejectsAReadOutOfQueuedOrder(t *testing.T) {
	reader := &batchResults{}
	batch := &pgx.Batch{}
	id := uuid.New()
	reader.queue(batch, getDeploymentView, id)
	reader.queue(batch, listDeploymentRegionViews, []uuid.UUID{id})
	_, err := New(reader).ListDeploymentRegionViews(t.Context(), []uuid.UUID{id})
	if err == nil || !strings.Contains(err.Error(), "out of the batch's queued order") {
		t.Fatalf("regions read before the view = %v, want an out-of-order error", err)
	}
	reader = &batchResults{}
	reader.queue(batch, listDeploymentRegionViews, []uuid.UUID{id})
	if _, err = New(reader).GetDeploymentView(t.Context(), id); err == nil ||
		!strings.Contains(err.Error(), "out of the batch's queued order") {
		t.Fatalf("view read when the regions were queued = %v, want an out-of-order error", err)
	}
}

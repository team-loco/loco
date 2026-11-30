package audit_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
)

const insertSystemRecord = `
	INSERT INTO audit_log (action, principal_type, credential_type, occurred_at)
	SELECT 'org.updated', 'system', 'none', now() - $1::interval FROM generate_series(1, $2)`

// publish marks every record as published to the stream.
func publish(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	const mark = `UPDATE audit_log SET stream_position = seq WHERE stream_position IS NULL`
	if _, err := pool.Exec(t.Context(), mark); err != nil {
		t.Fatal(err)
	}
}

func seqs(t *testing.T, pool *pgxpool.Pool) map[int64]bool {
	t.Helper()
	rows, err := pool.Query(t.Context(), `SELECT seq FROM audit_log`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	left := map[int64]bool{}
	for rows.Next() {
		var seq int64
		if err = rows.Scan(&seq); err != nil {
			t.Fatal(err)
		}
		left[seq] = true
	}
	return left
}

func TestRetentionDeletesExpiredRecordsAndKeepsRecentOnes(t *testing.T) {
	t.Parallel()
	pool := dbtest.NewPool(t)
	expired := 2*audit.RetentionBatch + 1
	if _, err := pool.Exec(t.Context(), insertSystemRecord, "2 hours", expired); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), insertSystemRecord, "1 minute", 1); err != nil {
		t.Fatal(err)
	}
	publish(t, pool)
	if err := audit.DeleteExpired(t.Context(), genDb.New(pool), time.Hour); err != nil {
		t.Fatal(err)
	}
	if left := seqs(t, pool); len(left) != 1 {
		t.Fatalf("records left = %d, want the recent one", len(left))
	}
}

func TestRetentionKeepsReferencedRecordsAndStillDeletesTheRest(t *testing.T) {
	t.Parallel()
	pool := dbtest.NewPool(t)
	const table = `CREATE TABLE audit_reference (audit_id UUID NOT NULL REFERENCES audit_log (id) ON DELETE RESTRICT)`
	if _, err := pool.Exec(t.Context(), table); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), insertSystemRecord, "2 hours", audit.RetentionBatch+10); err != nil {
		t.Fatal(err)
	}
	// The oldest records fill a whole batch, so the job must move past them.
	const reference = `INSERT INTO audit_reference SELECT id FROM audit_log ORDER BY seq LIMIT $1`
	if _, err := pool.Exec(t.Context(), reference, audit.RetentionBatch); err != nil {
		t.Fatal(err)
	}
	publish(t, pool)
	q := genDb.New(pool)
	if err := audit.DeleteExpired(t.Context(), q, time.Hour); err != nil {
		t.Fatal(err)
	}
	if left := seqs(t, pool); len(left) != audit.RetentionBatch {
		t.Fatalf("records left = %d, want the %d referenced", len(left), audit.RetentionBatch)
	}
	if _, err := pool.Exec(t.Context(), `DELETE FROM audit_reference`); err != nil {
		t.Fatal(err)
	}
	if err := audit.DeleteExpired(t.Context(), q, time.Hour); err != nil {
		t.Fatal(err)
	}
	if left := seqs(t, pool); len(left) != 0 {
		t.Fatalf("records left = %d after the references went, want none", len(left))
	}
}

func TestDeletingAccountsAndTenantsKeepsAuditRecords(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	var workspaceID uuid.UUID
	if err := f.pool.QueryRow(ctx,
		`INSERT INTO workspaces (org_id, name, created_by) VALUES ($1, 'default', $2) RETURNING id`,
		f.orgID, f.userID).Scan(&workspaceID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO audit_log (action, org_id, workspace_id, principal_type, principal_id, credential_type)
		VALUES ('workspace.updated', $1, $2, 'user', $3, 'session')`, f.orgID, workspaceID, f.userID); err != nil {
		t.Fatal(err)
	}
	if err := f.queries.DeleteWorkspace(ctx, workspaceID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `DELETE FROM user_scopes WHERE user_id = $1`, f.userID); err != nil {
		t.Fatal(err)
	}
	if err := f.queries.DeleteOrg(ctx, f.orgID); err != nil {
		t.Fatal(err)
	}
	if err := f.queries.DeleteUser(ctx, f.userID); err != nil {
		t.Fatal(err)
	}
	if left := seqs(t, f.pool); len(left) != 1 {
		t.Fatalf("audit records after deleting the workspace, organization and user = %d, want 1", len(left))
	}
}

func TestRetentionKeepsExpiredRecordsTheStreamHasNotPublished(t *testing.T) {
	t.Parallel()
	pool := dbtest.NewPool(t)
	if _, err := pool.Exec(t.Context(), insertSystemRecord, "2 hours", 1); err != nil {
		t.Fatal(err)
	}
	q := genDb.New(pool)
	if err := audit.DeleteExpired(t.Context(), q, time.Hour); err != nil {
		t.Fatal(err)
	}
	if left := seqs(t, pool); len(left) != 1 {
		t.Fatalf("unpublished records left = %d, want 1", len(left))
	}
	if err := events.Publish(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	if err := audit.DeleteExpired(t.Context(), q, time.Hour); err != nil {
		t.Fatal(err)
	}
	if left := seqs(t, pool); len(left) != 0 {
		t.Fatalf("published records left = %d, want none", len(left))
	}
}

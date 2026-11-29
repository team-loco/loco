package dbtest

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// AuditRecord commits a system audit record of the action, for tests that write the builds,
// deployments or secrets that reference one, and returns its ID.
func AuditRecord(t *testing.T, pool *pgxpool.Pool, action string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := pool.QueryRow(t.Context(),
		`INSERT INTO audit_log (action, principal_type, credential_type) VALUES ($1, 'system', 'none') RETURNING id`,
		action,
	).Scan(&id); err != nil {
		t.Fatalf("insert audit record %s: %v", action, err)
	}
	return id
}

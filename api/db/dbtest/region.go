package dbtest

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	genDb "github.com/team-loco/loco/api/gen/db"
)

func SeedRegion(t *testing.T, pool *pgxpool.Pool, code string) {
	t.Helper()
	if err := genDb.New(pool).UpsertRegion(t.Context(), code); err != nil {
		t.Fatalf("seed region %s: %v", code, err)
	}
}

package storagecount

import (
	"testing"

	"github.com/google/uuid"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
)

func TestAFailedCountKeepsTheLastAndStopsNoOther(t *testing.T) {
	pool := dbtest.NewPool(t)
	counter := New(genDb.New(pool))
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	broken, working := uuid.New(), uuid.New()
	exec("INSERT INTO regions (code) VALUES ('us-ca-1') ON CONFLICT DO NOTHING")
	for _, id := range []uuid.UUID{broken, working} {
		exec(`INSERT INTO clusters (id, name, region, provider, is_active, is_default)
			VALUES ($1, $2, 'us-ca-1', 'kind', true, false)`, id, id.String())
	}
	if err := counter.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	exec("UPDATE cluster_storage SET counted_at = '2020-06-01'")
	exec("ALTER TABLE cluster_storage ADD CHECK (cluster_id <> '" + broken.String() + "') NOT VALID")
	if err := counter.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, err := genDb.New(pool).ListClusterStorage(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	counted := map[uuid.UUID]int{}
	for _, row := range rows {
		if row.CountedAt != nil {
			counted[row.ID] = row.CountedAt.Year()
		}
	}
	if counted[broken] != 2020 || counted[working] <= 2020 {
		t.Errorf("counted in %v, want %s in 2020 and %s this year", counted, broken, working)
	}
}

package storagecount

import (
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
)

func TestTheLongestUntriedClusterComesFirst(t *testing.T) {
	pool := dbtest.NewPool(t)
	queries := genDb.New(pool)
	ids := registerClusters(t, pool, 4)
	counted, earlier, failed, untried := ids[0], ids[1], ids[2], ids[3]
	if _, err := pool.Exec(t.Context(), `
		INSERT INTO cluster_storage (cluster_id, counted_at, failed_at) VALUES
			($1, now() - interval '2 hours', NULL),
			($2, now() - interval '3 hours', NULL),
			($3, now() - interval '9 hours', now() - interval '1 hour')`, counted, earlier, failed); err != nil {
		t.Fatal(err)
	}
	got, err := queries.ListClustersToCount(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := []uuid.UUID{untried, earlier, counted, failed}; !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

func registerClusters(t *testing.T, pool *pgxpool.Pool, n int) []uuid.UUID {
	t.Helper()
	if _, err := pool.Exec(t.Context(),
		"INSERT INTO regions (code) VALUES ('us-ca-1') ON CONFLICT DO NOTHING"); err != nil {
		t.Fatal(err)
	}
	ids := make([]uuid.UUID, n)
	for i := range ids {
		ids[i] = uuid.New()
		if _, err := pool.Exec(t.Context(), `INSERT INTO clusters (id, name, region, provider, is_active, is_default)
			VALUES ($1, $2, 'us-ca-1', 'kind', true, false)`, ids[i], ids[i].String()); err != nil {
			t.Fatal(err)
		}
	}
	return ids
}

func TestAFailedCountKeepsTheLastAndStopsNoOther(t *testing.T) {
	pool := dbtest.NewPool(t)
	counter := New(genDb.New(pool))
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	ids := registerClusters(t, pool, 2)
	broken, working := ids[0], ids[1]
	if err := counter.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	exec("UPDATE cluster_storage SET counted_at = '2020-06-01'")
	exec("ALTER TABLE cluster_storage ADD CHECK (cluster_id <> '" + broken.String() + "' OR counted_at < '2021-01-01')")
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
	var failed uuid.UUID
	if err = pool.QueryRow(t.Context(),
		"SELECT cluster_id FROM cluster_storage WHERE failed_at IS NOT NULL").Scan(&failed); err != nil {
		t.Fatal(err)
	}
	if failed != broken {
		t.Errorf("failed = %s, want %s", failed, broken)
	}
}

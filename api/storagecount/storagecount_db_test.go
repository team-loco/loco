package storagecount

import (
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
)

func TestTheLongestUncountedClusterComesFirst(t *testing.T) {
	pool := dbtest.NewPool(t)
	queries := genDb.New(pool)
	ids := registerClusters(t, pool, 3)
	for i, id := range ids[:2] {
		if err := queries.CountClusterStorage(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(
			t.Context(),
			"UPDATE cluster_storage SET counted_at = now() - $2 * interval '1 hour' WHERE cluster_id = $1",
			id,
			i,
		); err != nil {
			t.Fatal(err)
		}
	}
	got, err := queries.ListClustersToCount(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := []uuid.UUID{ids[2], ids[1], ids[0]}; !slices.Equal(got, want) {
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

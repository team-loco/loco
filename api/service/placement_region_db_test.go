package service

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestLivePlacementIsUniquePerResourceEnvironmentAndRegion(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := createTestDeployment(t, f, sameRegionSpec); err != nil {
		t.Fatal(err)
	}
	insert := `INSERT INTO placements (resource_id, environment_id, region, cluster_id, desired_spec, desired_deleted)
 SELECT resource_id, environment_id, region, $2, desired_spec, $3 FROM placements WHERE resource_id = $1`
	_, err := f.pool.Exec(t.Context(), insert, f.resourceID, f.otherCluster, false)
	var constraint *pgconn.PgError
	if !errors.As(err, &constraint) {
		t.Fatalf("duplicate live placement: %v", err)
	}
	if constraint.Code != "23505" || constraint.ConstraintName != "idx_placements_live_region" {
		t.Fatalf("duplicate live placement: %v", err)
	}
	if _, err = f.pool.Exec(t.Context(), insert, f.resourceID, f.otherCluster, true); err != nil {
		t.Fatalf("retired placement: %v", err)
	}
	if _, err = f.pool.Exec(
		t.Context(),
		"UPDATE placements SET desired_deleted = true WHERE resource_id = $1",
		f.resourceID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err = f.pool.Exec(t.Context(), `UPDATE placements SET desired_deleted = false
WHERE resource_id = $1 AND cluster_id = $2`, f.resourceID, f.otherCluster); err != nil {
		t.Fatalf("replacement live placement: %v", err)
	}
}

func TestClusterRequiresARegion(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	_, err := f.pool.Exec(t.Context(), "UPDATE clusters SET region = 'unregistered' WHERE id = $1", f.clusterID)
	var constraint *pgconn.PgError
	if !errors.As(err, &constraint) || constraint.Code != "23503" {
		t.Fatalf("unregistered region: %v", err)
	}
}

package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	genDb "github.com/team-loco/loco/api/gen/db"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

type queryTrace struct {
	query string
	args  []any
}

func (tracer *queryTrace) TraceQueryStart(
	ctx context.Context,
	_ *pgx.Conn,
	data pgx.TraceQueryStartData,
) context.Context {
	tracer.query, tracer.args = data.SQL, data.Args
	return ctx
}

func (*queryTrace) TraceQueryEnd(_ context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {}

type queryPlan struct {
	Relation  string      `json:"Relation Name"`
	Rows      float64     `json:"Actual Rows"`
	Loops     float64     `json:"Actual Loops"`
	Filtered  float64     `json:"Rows Removed by Filter"`
	Rechecked float64     `json:"Rows Removed by Index Recheck"`
	Children  []queryPlan `json:"Plans"`
}

func (plan queryPlan) rowsExamined(relation string) float64 {
	var rows float64
	if plan.Relation == relation {
		rows = plan.Loops * (plan.Rows + plan.Filtered + plan.Rechecked)
	}
	for _, child := range plan.Children {
		rows += child.rowsExamined(relation)
	}
	return rows
}

// explainQuery runs the one query run sends and returns its executed plan.
func explainQuery(t *testing.T, pool *pgxpool.Pool, run func(*genDb.Queries) error) queryPlan {
	t.Helper()
	tracer := &queryTrace{}
	cfg := pool.Config()
	cfg.ConnConfig.Tracer = tracer
	traced, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer traced.Close()
	if err := run(genDb.New(traced)); err != nil {
		t.Fatal(err)
	}
	if tracer.query == "" {
		t.Fatal("query was not captured")
	}
	var raw []byte
	if err := pool.QueryRow(t.Context(), "EXPLAIN (ANALYZE, FORMAT JSON) "+tracer.query, tracer.args...).
		Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var plans []struct {
		Plan queryPlan `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil {
		t.Fatal(err)
	}
	if len(plans) != 1 {
		t.Fatalf("query plans = %d, want 1", len(plans))
	}
	return plans[0].Plan
}

func TestQuietClusterActivityDoesNotReadUnrelatedEventRows(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := f.pool.Exec(t.Context(), `INSERT INTO events(type, producer_type, subject_type, subject_id)
SELECT 'cluster.health_changed', 'agent', 'cluster', $1 FROM generate_series(1, 20000)`, uuid.New()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), "ANALYZE events"); err != nil {
		t.Fatal(err)
	}
	plan := explainQuery(t, f.pool, func(q *genDb.Queries) error {
		rows, err := q.ListClusterEvents(
			t.Context(),
			genDb.ListClusterEventsParams{ClusterID: &f.clusterID, RowLimit: clusterRecordLimit},
		)
		if err == nil && len(rows) != 0 {
			t.Fatalf("quiet cluster events = %v", rows)
		}
		return err
	})
	examined := plan.rowsExamined("events")
	t.Logf("quiet cluster examined %.0f event rows with 20000 unrelated events retained", examined)
	if examined != 0 {
		t.Fatalf("quiet cluster read %.0f unrelated event rows", examined)
	}
}

func TestPreviousDeploymentLookupDoesNotReadOtherResourcesRegions(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	current, err := f.deploy(t.Context(), staticSpec)
	if err != nil {
		t.Fatal(err)
	}
	var workspaceID uuid.UUID
	if err := f.pool.QueryRow(t.Context(), "SELECT workspace_id FROM resources WHERE id = $1", f.resourceID).
		Scan(&workspaceID); err != nil {
		t.Fatal(err)
	}
	other := f.tenant.resource(t, workspaceID, "other", &resourcev1.ServiceSpec{})
	if _, err := f.pool.Exec(t.Context(), `
WITH d AS (
    INSERT INTO deployment_requests (resource_id, environment_id, spec, spec_version, trigger, requested_by_audit_id)
    SELECT $1, $2, '{}', 1, 'deploy', $3 FROM generate_series(1, 20000) RETURNING id
)
INSERT INTO deployment_region_results (deployment_id, region, cluster_id, outcome, deployed, placed_at, started_at)
SELECT id, $4, $5, 'superseded', true, NOW(), NOW() FROM d`,
		other, f.envID, f.requestedBy, testRegion, f.clusterID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), "ANALYZE deployment_requests, deployment_region_results"); err != nil {
		t.Fatal(err)
	}
	plan := explainQuery(t, f.pool, func(q *genDb.Queries) error {
		_, err := q.PreviousLiveDeploymentForCluster(t.Context(), genDb.PreviousLiveDeploymentForClusterParams{
			DeploymentID: current, ClusterID: f.clusterID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err == nil {
			t.Fatal("a first deployment has no previous one")
		}
		return err
	})
	examined := plan.rowsExamined("deployment_region_results")
	t.Logf("examined %.0f region results with 20000 of another resource retained", examined)
	if examined > 100 {
		t.Fatalf("previous deployment lookup read %.0f region results of other deployments", examined)
	}
}

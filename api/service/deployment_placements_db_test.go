package service

import (
	"maps"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
)

// The newer deployment runs one region on one cluster while a second cluster drains it; both report
// replicas. The draining placement, inserted second, has the lower ID. The older deployment's finished
// region is the same region.
const regionViewsFixtureSQL = `
WITH org AS (INSERT INTO organizations (name) VALUES ('o') RETURNING id),
ws AS (INSERT INTO workspaces (org_id, name, created_by) SELECT id, 'w', $1 FROM org RETURNING id),
env AS (INSERT INTO environments (workspace_id, slug, name, created_by)
  SELECT id, 'production', 'production', $1 FROM ws RETURNING id, workspace_id),
res AS (INSERT INTO resources (id, workspace_id, slug, partial, name, type, description, created_by)
  SELECT $2, workspace_id, 'web', 'web', 'web', 'service', '', $1 FROM env RETURNING id),
audit AS (INSERT INTO audit_log (action, principal_type, credential_type)
  VALUES ('deploy', 'system', 'none') RETURNING id)
INSERT INTO deployment_requests (id, resource_id, environment_id, spec, spec_version, trigger, requested_by_audit_id,
  created_at)
SELECT d.id, res.id, env.id, '{"regions":{"us-ca-1":{"minReplicas":2}}}', 1, 'deploy', audit.id, d.at
FROM res, env, audit, (VALUES ($3::uuid, now() - interval '1 hour'), ($4::uuid, now())) d(id, at)`

const regionViewsResultSQL = `
INSERT INTO deployment_region_results (deployment_id, region, cluster_id, outcome, superseded_by, deployed, snapshot)
VALUES ($1, $2, $3, 'superseded', $4, true, '{"replicas":[{"name":"snapshot"}]}')`

const regionViewsPlacementsSQL = `
INSERT INTO placements (id, resource_id, environment_id, cluster_id, region, status, deployed, deployment_id,
  reported_deployment_id, desired_spec, desired_deleted, observed_revision, ready_replicas, rollout)
SELECT p.id, d.resource_id, d.environment_id, p.cluster_id, $2, 'running', true, d.id, d.id,
  CASE WHEN NOT p.draining THEN '{}'::jsonb END, p.draining, 1, 1, p.rollout
FROM deployment_requests d, (VALUES
  ('ffffffff-ffff-7fff-bfff-ffffffffffff'::uuid, $3::uuid, false, '{"replicas":[{"name":"c"}]}'::jsonb),
  ('00000000-0000-7000-8000-000000000001'::uuid, $4::uuid, true, '{"replicas":[{"name":"a"},{"name":"b"}]}'::jsonb)
) p(id, cluster_id, draining, rollout)
WHERE d.id = $1`

// seedRegionViews seeds the fixture above and returns the pool and the older and newer deployments.
func seedRegionViews(t *testing.T) (*pgxpool.Pool, uuid.UUID, uuid.UUID) {
	t.Helper()
	pool := dbtest.NewPool(t)
	ctx := t.Context()
	dbtest.SeedRegion(t, pool, testRegion)
	var clusters [2]uuid.UUID
	for i := range clusters {
		err := pool.QueryRow(ctx, `INSERT INTO clusters (name, region, provider, is_active, is_default)
			VALUES ($1, $2, 'kind', true, false) RETURNING id`, uuid.NewString(), testRegion).Scan(&clusters[i])
		if err != nil {
			t.Fatalf("add cluster: %v", err)
		}
	}
	var user uuid.UUID
	err := pool.QueryRow(ctx, `INSERT INTO users (email) VALUES ('u@example.com') RETURNING id`).Scan(&user)
	if err != nil {
		t.Fatalf("add user: %v", err)
	}
	resource, older, newer := uuid.New(), uuid.New(), uuid.New()
	if _, err := pool.Exec(ctx, regionViewsFixtureSQL, user, resource, older, newer); err != nil {
		t.Fatalf("seed deployments: %v", err)
	}
	if _, err := pool.Exec(ctx, regionViewsResultSQL, older, testRegion, clusters[0], newer); err != nil {
		t.Fatalf("seed finished region: %v", err)
	}
	if _, err := pool.Exec(ctx, regionViewsPlacementsSQL, newer, testRegion, clusters[0], clusters[1]); err != nil {
		t.Fatalf("seed placements: %v", err)
	}
	return pool, older, newer
}

func TestGetDeploymentJoinsReplicasByPlacementAndKeepsFinishedSnapshots(t *testing.T) {
	t.Parallel()
	pool, older, newer := seedRegionViews(t)
	for _, tt := range []struct {
		name     string
		id       uuid.UUID
		live     bool
		previous string
		replicas []string
	}{
		{name: "live region joins its placements' replicas by placement", id: newer, live: true,
			previous: older.String(), replicas: []string{"a", "b", "c"}},
		{name: "finished region shows its snapshot", id: older, replicas: []string{"snapshot"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			row, regions, err := genDb.GetDeploymentSnapshot(t.Context(), pool, tt.id)
			if err != nil {
				t.Fatal(err)
			}
			deployment, err := deploymentProto(row, regions)
			if err != nil {
				t.Fatal(err)
			}
			placements := deployment.GetPlacements()
			if len(placements) != 1 {
				t.Fatalf("placements = %v, want one", placements)
			}
			var names []string
			for _, replica := range placements[0].GetReplicas() {
				names = append(names, replica.GetName())
			}
			got := placements[0]
			matches := got.GetLive() == tt.live && got.GetPreviousDeploymentId() == tt.previous &&
				slices.Equal(names, tt.replicas)
			if !matches {
				t.Errorf("placement live %v, previous %q, replicas %v; want %v, %q, %v",
					got.GetLive(), got.GetPreviousDeploymentId(), names, tt.live, tt.previous, tt.replicas)
			}
		})
	}
}

func TestDeploymentsToProtoGivesEachDeploymentOnlyItsOwnRegions(t *testing.T) {
	t.Parallel()
	pool, older, newer := seedRegionViews(t)
	q := genDb.New(pool)
	views := make([]genDb.GetDeploymentViewRow, 0, 2)
	for _, id := range []uuid.UUID{newer, older} {
		view, err := q.GetDeploymentView(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		views = append(views, view)
	}
	deployments, err := deploymentsToProto(t.Context(), q, views)
	if err != nil {
		t.Fatal(err)
	}
	live := map[string][]bool{}
	for _, deployment := range deployments {
		for _, placement := range deployment.GetPlacements() {
			live[deployment.GetId()] = append(live[deployment.GetId()], placement.GetLive())
		}
	}
	want := map[string][]bool{newer.String(): {true}, older.String(): {false}}
	if !maps.EqualFunc(live, want, slices.Equal) {
		t.Errorf("live placements by deployment = %v, want %v", live, want)
	}
}

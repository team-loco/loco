package events

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
)

// genericPlanPool connects like pool but plans every statement without its parameter values, as a prepared
// statement does after a few executions.
func genericPlanPool(t *testing.T, pool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	cfg := pool.Config()
	cfg.ConnConfig.RuntimeParams["plan_cache_mode"] = "force_generic_plan"
	generic, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(generic.Close)
	return generic
}

// checkScanBound runs the statement recorded from a List call as the plan it gets with its parameter values
// and as the plan it gets without them, and checks that each returns want rows and examines at most 1000 events.
func checkScanBound(t *testing.T, pools map[string]*pgxpool.Pool, recorded *recordingDB, want int) {
	t.Helper()
	for mode, pool := range pools {
		var raw []byte
		if err := pool.QueryRow(t.Context(), "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+recorded.sql, recorded.args...).
			Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var plans []struct {
			Plan auditScanPlan `json:"Plan"`
		}
		if err := json.Unmarshal(raw, &plans); err != nil {
			t.Fatal(err)
		}
		if plans[0].Plan.Rows != float64(want) {
			t.Errorf("%s plan: rows = %.0f, want %d: %s", mode, plans[0].Plan.Rows, want, raw)
		}
		if scanned := plans[0].Plan.eventsScanned(); scanned > 1000 {
			t.Errorf("%s plan examined %.0f events for %d results: %s", mode, scanned, want, raw)
		}
	}
}

// recordingDB keeps the statement of the last Query, which List ran, with its arguments.
type recordingDB struct {
	genDb.DBTX
	sql  string
	args []any
}

func (r *recordingDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.sql, r.args = sql, args
	return r.DBTX.Query(ctx, sql, args...)
}

const customPlan = "custom"
const genericPlan = "generic"

func TestAuditFilterScanBounds(t *testing.T) {
	pool := dbtest.NewPool(t)
	org, workspace, resource, environment := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	_, err := pool.Exec(t.Context(), `
INSERT INTO events (type, org_id, workspace_id, resource_id, environment_id, producer_type, occurred_at)
SELECT CASE WHEN g = 1 THEN 'rare' ELSE 'common' END,
       $1, $2, $3, CASE WHEN g = 1 THEN $4::uuid END, 'api',
       '2026-01-01'::timestamptz + (50001 - g) * interval '1 second'
FROM generate_series(1, 50000) g`, org, workspace, resource, environment)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(t.Context(), "ANALYZE events"); err != nil {
		t.Fatal(err)
	}
	pools := map[string]*pgxpool.Pool{customPlan: pool, genericPlan: genericPlanPool(t, pool)}
	at := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	for _, scope := range []struct {
		name                    string
		workspaceID, resourceID *uuid.UUID
	}{
		{"organization", nil, nil},
		{"workspace", &workspace, nil},
		{"resource", &workspace, &resource},
	} {
		for _, filter := range []struct {
			name        string
			environment *uuid.UUID
			start, end  *time.Time
			filter      Filter
			want        int
		}{
			{name: "rare type", filter: Filter{Types: []string{rareType}}, want: 1},
			{name: "multiple types", filter: Filter{Types: []string{rareType, absentName}}, want: 1},
			{name: "absent type", filter: Filter{Types: []string{absentName}}},
			{name: "environment", environment: &environment, want: 1},
			{name: "time window", start: new(at.Add(25000 * time.Second)),
				end: new(at.Add(25100 * time.Second)), want: 100},
			{name: "start", start: new(at.Add(49901 * time.Second)), want: 100},
			{name: "end", end: new(at.Add(101 * time.Second)), want: 100},
		} {
			t.Run(scope.name+"/"+filter.name, func(t *testing.T) {
				recorder := &recordingDB{DBTX: pool}
				if _, err := List(t.Context(), recorder, Query{
					OrgID: org, WorkspaceID: scope.workspaceID, ResourceID: scope.resourceID,
					EnvironmentID: filter.environment, Start: filter.start, End: filter.end, Filter: filter.filter,
					Limit: 101,
				}); err != nil {
					t.Fatal(err)
				}
				checkScanBound(t, pools, recorder, filter.want)
			})
		}
	}
}

type auditScanPlan struct {
	Relation string          `json:"Relation Name"`
	Rows     float64         `json:"Actual Rows"`
	Removed  float64         `json:"Rows Removed by Filter"`
	Loops    float64         `json:"Actual Loops"`
	Plans    []auditScanPlan `json:"Plans"`
}

func (p auditScanPlan) eventsScanned() float64 {
	n := float64(0)
	if p.Relation == "events" {
		n = (p.Rows + p.Removed) * p.Loops
	}
	for _, child := range p.Plans {
		n += child.eventsScanned()
	}
	return n
}

const (
	rareType   = "rare"
	absentName = "absent"
	webName    = "web"
	rareName   = "rare-resource"
)

func TestFilterScanBounds(t *testing.T) {
	pool := dbtest.NewPool(t)
	queries := genDb.New(pool)
	user, err := queries.CreateUser(t.Context(), genDb.CreateUserParams{Email: "scan@acme.test"})
	if err != nil {
		t.Fatal(err)
	}
	org, err := queries.CreateOrganization(t.Context(), genDb.CreateOrganizationParams{
		Name: "scan", CreatedBy: &user.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := queries.CreateWorkspace(t.Context(), genDb.CreateWorkspaceParams{
		OrgID: org.ID, Name: "scan", CreatedBy: user.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	resources := map[string]uuid.UUID{}
	for _, name := range []string{webName, rareName} {
		resources[name], err = queries.CreateResource(t.Context(), genDb.CreateResourceParams{
			CreatedBy: user.ID, WorkspaceID: workspace, Slug: name, Name: name, Type: genDb.ResourceTypeService,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// 50,000 common events, and the oldest event of the scope with a rare value for every key.
	if _, err = pool.Exec(t.Context(), `
INSERT INTO events (type, org_id, workspace_id, resource_id, producer_type, reason, data, request_id, occurred_at)
SELECT CASE WHEN g = 1 THEN 'deployment.failed' ELSE 'build.created' END, $1, $2,
       CASE WHEN g = 1 THEN $4::uuid ELSE $3::uuid END,
       CASE WHEN g = 1 THEN 'builder' ELSE 'api' END::producer_type,
       CASE WHEN g = 1 THEN 'rare_reason' ELSE 'restarting' END,
       jsonb_build_object('region', CASE WHEN g = 1 THEN 'rare-region' ELSE 'us-ca-1' END),
       CASE WHEN g = 1 THEN 'rare-request' END,
       '2026-01-01'::timestamptz + (50001 - g) * interval '1 second'
FROM generate_series(1, 50000) g`, org.ID, workspace, resources[webName], resources[rareName]); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(t.Context(), "ANALYZE events"); err != nil {
		t.Fatal(err)
	}
	pools := map[string]*pgxpool.Pool{customPlan: pool, genericPlan: genericPlanPool(t, pool)}
	// Only a type or a request ID has an index that finds a rare value without reading the scope's newer
	// events, so the other rare and unmatched cases check the rows alone.
	for _, tc := range []struct {
		name    string
		filter  Filter
		want    int
		bounded bool
	}{
		{"common type", Filter{Types: []string{"build.created"}}, 26, true},
		{"common severity", Filter{Severities: []string{"normal"}}, 26, true},
		{"common region", Filter{Regions: []string{"us-ca-1"}}, 26, true},
		{"common reason", Filter{Reasons: []string{"restarting"}}, 26, true},
		{"common producer", Filter{Producers: []string{"api"}}, 26, true},
		{"common resource name", Filter{Resources: []string{webName}}, 26, true},
		{"common resource slug", Filter{Resources: []string{webName, absentName}}, 26, true},
		{"common every key", Filter{
			Types: []string{"build.created"}, Severities: []string{"normal"}, Regions: []string{"us-ca-1"},
			Reasons: []string{"restarting"}, Producers: []string{"api"}, Resources: []string{webName},
		}, 26, true},
		{"rare type", Filter{Types: []string{"deployment.failed"}}, 1, true},
		{"rare request", Filter{RequestID: "rare-request"}, 1, true},
		{"rare resource", Filter{Resources: []string{rareName}}, 1, false},
		{"rare severity", Filter{Severities: []string{"error"}}, 1, false},
		{"rare region", Filter{Regions: []string{"rare-region"}}, 1, false},
		{"rare reason", Filter{Reasons: []string{"rare_reason"}}, 1, false},
		{"rare producer", Filter{Producers: []string{"builder"}}, 1, false},
		{"unmatched request", Filter{RequestID: absentName}, 0, true},
		{"unmatched resource", Filter{Resources: []string{absentName}}, 0, false},
		{"unmatched region", Filter{Regions: []string{absentName}}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := &recordingDB{DBTX: pool}
			got, err := List(t.Context(), recorder, Query{OrgID: org.ID, Filter: tc.filter, Limit: 26})
			if err != nil || len(got) != tc.want {
				t.Fatalf("List = %d events (%v), want %d", len(got), err, tc.want)
			}
			if tc.bounded {
				checkScanBound(t, pools, recorder, tc.want)
			}
		})
	}
}

func TestClusterEventSearchCountsAndPagesTheWholeHistory(t *testing.T) {
	t.Parallel()
	pool := dbtest.NewPool(t)
	cluster, other := uuid.New(), uuid.New()
	var wanted []int64
	for i := range 30 {
		target := cluster
		if i%2 == 1 {
			target = other
		}
		var seq int64
		err := pool.QueryRow(t.Context(), `INSERT INTO events
   (type,producer_type,producer_id,subject_type,subject_id,message,data)
   VALUES ('cluster.degraded','agent',$1,'cluster',$1,$2,'{}') RETURNING seq`, target, "upstream registry unavailable").
			Scan(&seq)
		if err != nil {
			t.Fatal(err)
		}
		if target == cluster {
			wanted = append(wanted, seq)
		}
	}
	if _, err := pool.Exec(
		t.Context(),
		`INSERT INTO events
   (type,producer_type,producer_id,subject_type,subject_id,message,data)
 SELECT 'cluster.degraded','agent',$1,'cluster',$1,'irrelevant','{}' FROM generate_series(1,5000)`,
		other,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), "ANALYZE events"); err != nil {
		t.Fatal(err)
	}
	q := Query{ClusterID: &cluster, Limit: 5, Filter: Filter{Query: "REGISTRY"}}
	recorded := &recordingDB{DBTX: pool}
	if _, err := List(t.Context(), recorded, q); err != nil {
		t.Fatal(err)
	}
	checkScanBound(t, map[string]*pgxpool.Pool{customPlan: pool, genericPlan: genericPlanPool(t, pool)}, recorded, 5)
	count, err := Count(t.Context(), pool, Query{ClusterID: &cluster, Limit: 100, Filter: q.Filter})
	if err != nil {
		t.Fatal(err)
	}
	if count != 15 {
		t.Fatalf("count=%d, want 15 without duplicate subject/producer matches", count)
	}
	var got []int64
	for {
		entries, readErr := List(t.Context(), pool, q)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if len(entries) == 0 {
			break
		}
		for _, entry := range entries {
			got = append(got, entry.Seq)
		}
		q.BeforeSeq = entries[len(entries)-1].Seq
	}
	for i, seq := range got {
		if seq != wanted[len(wanted)-1-i] {
			t.Fatalf("page order=%v, want reverse of %v", got, wanted)
		}
	}
	if len(got) != len(wanted) {
		t.Fatalf("pages=%v, want %v", got, wanted)
	}
	q.BeforeSeq = 0
	q.Filter.Query = "no such failure"
	entries, err := List(t.Context(), pool, q)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("search returned unrelated events: %v", entries)
	}
}

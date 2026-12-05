package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
)

const (
	eventTable         = "events"
	eventTypeFacet     = "type"
	tailHistoryCase    = "tail history"
	clusterCustomPlan  = "custom"
	clusterGenericPlan = "generic"
)

// Passing page/count/stream cases retain the combined 1000-row bound.
func checkClusterScanBound(t *testing.T, pools map[string]*pgxpool.Pool, recorded *clusterRecordingDB, want int) {
	t.Helper()
	checkClusterPlans(t, pools, recorded, want, 0)
}

// Reversed publication and sequence order can require traversing the selected cluster's keys.
// Only the explicitly named tail-history/facet cases use this bound; payloads remain bounded.
func checkPublicationHistoryBound(
	t *testing.T,
	pools map[string]*pgxpool.Pool,
	recorded *clusterRecordingDB,
	want int,
	selectedKeys int64,
) {
	t.Helper()
	if selectedKeys <= 0 {
		t.Fatal("publication-history fixture must have selected memberships")
	}
	checkClusterPlans(t, pools, recorded, want, selectedKeys)
}

func checkClusterPlans(
	t *testing.T,
	pools map[string]*pgxpool.Pool,
	recorded *clusterRecordingDB,
	want int,
	selectedKeys int64,
) {
	t.Helper()
	for mode, pool := range pools {
		raw := explainClusterRecorded(t, pool, recorded, mode)
		var plans []struct {
			Plan      clusterScanPlan `json:"Plan"`
			Planning  float64         `json:"Planning Time"`
			Execution float64         `json:"Execution Time"`
			JIT       struct {
				Functions int `json:"Functions"`
				Timing    struct {
					Total float64 `json:"Total"`
				} `json:"Timing"`
			} `json:"JIT"`
		}
		if err := json.Unmarshal(raw, &plans); err != nil {
			t.Fatal(err)
		}
		if plans[0].Plan.Rows != float64(want) {
			t.Errorf("%s plan: rows = %.0f, want %d: %s", mode, plans[0].Plan.Rows, want, raw)
		}
		scanned := plans[0].Plan.scanWork(t, selectedKeys > 0)
		t.Logf(
			"%s prepared plan: rows=%.0f projection=%.0f payload=%.0f relationships=%.0f "+
				"planning=%.3fms execution=%.3fms JIT=%d functions/%.3fms",
			mode,
			plans[0].Plan.Rows,
			scanned.projection,
			scanned.payload,
			scanned.relationships,
			plans[0].Planning,
			plans[0].Execution,
			plans[0].JIT.Functions,
			plans[0].JIT.Timing.Total,
		)
		if plans[0].JIT.Functions != 0 {
			t.Errorf(
				"%s event read compiled %d JIT functions (%.3fms): %s",
				mode,
				plans[0].JIT.Functions,
				plans[0].JIT.Timing.Total,
				raw,
			)
		}
		if selectedKeys == 0 {
			if scanned.projection+scanned.payload+scanned.relationships > 1000 {
				t.Errorf("%s combined scan bound exceeded: %+v for %d results: %s", mode, scanned, want, raw)
			}
		} else {
			if scanned.projection > float64(selectedKeys) {
				t.Errorf(
					"%s traversed %.0f projection keys, selected cluster has %d: %s",
					mode,
					scanned.projection,
					selectedKeys,
					raw,
				)
			}
			if scanned.payload+scanned.relationships > 1000 {
				t.Errorf("%s payload/relationship bound exceeded: %+v: %s", mode, scanned, raw)
			}
		}
	}
}

// EXPLAIN of an ordinary parameterized statement plans its inner query directly. EXPLAIN EXECUTE
// instead exercises the prepared statement's actual custom/generic cached plan.
func explainClusterRecorded(t *testing.T, pool *pgxpool.Pool, recorded *clusterRecordingDB, mode string) []byte {
	t.Helper()
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if rollbackErr := tx.Rollback(t.Context()); rollbackErr != nil && !errors.Is(rollbackErr, pgx.ErrTxClosed) {
			t.Error(rollbackErr)
		}
		if deallocateErr := conn.Conn().Deallocate(t.Context(), "events_scan_bound"); deallocateErr != nil {
			t.Error(deallocateErr)
		}
	}()
	setting := "SET LOCAL plan_cache_mode = force_custom_plan"
	if mode == clusterGenericPlan {
		setting = "SET LOCAL plan_cache_mode = force_generic_plan"
	}
	if _, err = tx.Exec(t.Context(), setting); err != nil {
		t.Fatal(err)
	}
	prepared, err := tx.Prepare(t.Context(), "events_scan_bound", recorded.sql)
	if err != nil {
		t.Fatal(err)
	}
	placeholders := make([]string, len(recorded.args))
	for i := range placeholders {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
	}
	// The simple protocol quotes the arguments as SQL literals. EXECUTE's utility statement cannot
	// bind protocol parameters; pgx performs the quoting, including arrays, UUIDs and timestamps.
	args := make([]any, len(recorded.args)+1)
	args[0] = pgx.QueryExecModeSimpleProtocol
	for i, arg := range recorded.args {
		encoded, encodeErr := conn.Conn().TypeMap().Encode(prepared.ParamOIDs[i], pgx.TextFormatCode, arg, nil)
		if encodeErr != nil {
			t.Fatal(encodeErr)
		}
		if value, ok := arg.(string); ok {
			args[i+1] = value
		} else if encoded != nil {
			args[i+1] = string(encoded)
		}
	}
	var raw []byte
	if err = tx.QueryRow(
		t.Context(),
		"EXPLAIN (ANALYZE, BUFFERS, SETTINGS, FORMAT JSON) EXECUTE events_scan_bound("+strings.Join(
			placeholders,
			",",
		)+")",
		args...).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var generic, custom int64
	if err := tx.QueryRow(t.Context(), `SELECT generic_plans, custom_plans
FROM pg_prepared_statements WHERE name = 'events_scan_bound'`).
		Scan(&generic, &custom); err != nil {
		t.Fatal(err)
	}
	if mode == clusterGenericPlan && generic != 1 {
		t.Fatalf("generic plan was not executed: generic=%d custom=%d", generic, custom)
	}
	if mode == clusterCustomPlan && custom != 1 {
		t.Fatalf("custom plan was not executed: generic=%d custom=%d", generic, custom)
	}
	return raw
}

// clusterRecordingDB keeps the statement of the last Query, which List ran, with its arguments.
type clusterRecordingDB struct {
	genDb.DBTX
	sql  string
	args []any
}

func (r *clusterRecordingDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.sql, r.args = sql, args
	return r.DBTX.Query(ctx, sql, args...)
}

func (r *clusterRecordingDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	r.sql, r.args = sql, args
	return r.DBTX.QueryRow(ctx, sql, args...)
}

type clusterScanPlan struct {
	Relation  string            `json:"Relation Name"`
	NodeType  string            `json:"Node Type"`
	Function  string            `json:"Function Name"`
	IndexCond string            `json:"Index Cond"`
	Rows      float64           `json:"Actual Rows"`
	Removed   float64           `json:"Rows Removed by Filter"`
	Rechecked float64           `json:"Rows Removed by Index Recheck"`
	Loops     float64           `json:"Actual Loops"`
	Plans     []clusterScanPlan `json:"Plans"`
}

type clusterScanWork struct{ projection, payload, relationships float64 }

func (p clusterScanPlan) scanWork(t *testing.T, requireClusterIndex bool) clusterScanWork {
	t.Helper()
	var work clusterScanWork
	if p.NodeType == "Function Scan" && p.Function != "unnest" {
		t.Errorf("opaque function scan hides read work: %s", p.Function)
	}
	rows := (p.Rows + p.Removed + p.Rechecked) * p.Loops
	switch p.Relation {
	case "event_clusters":
		work.projection = rows
		if requireClusterIndex && !p.clusterIndexCondition() {
			t.Errorf("projection access lacks cluster_id in its index condition: %+v", p)
		}
	case eventTable:
		work.payload = rows
	case "builds", "deployment_requests", "deployment_region_results", "placements":
		work.relationships = rows
	}
	for _, child := range p.Plans {
		other := child.scanWork(t, requireClusterIndex)
		work.projection += other.projection
		work.payload += other.payload
		work.relationships += other.relationships
	}
	return work
}

func (p clusterScanPlan) clusterIndexCondition() bool {
	if strings.Contains(p.IndexCond, "cluster_id") {
		return true
	}
	// An AND is scoped if any input is scoped; every OR input must be scoped.
	if p.NodeType == "BitmapOr" {
		if len(p.Plans) == 0 {
			return false
		}
		for _, child := range p.Plans {
			if !child.clusterIndexCondition() {
				return false
			}
		}
		return true
	}
	if p.NodeType == "Bitmap Heap Scan" || p.NodeType == "BitmapAnd" {
		for _, child := range p.Plans {
			if child.clusterIndexCondition() {
				return true
			}
		}
	}
	return false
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
	if _, err := pool.Exec(t.Context(), "ANALYZE events; ANALYZE event_clusters"); err != nil {
		t.Fatal(err)
	}
	q := Query{ClusterID: &cluster, Limit: 5, Filter: Filter{Query: "REGISTRY"}}
	recorded := &clusterRecordingDB{DBTX: pool}
	if _, err := List(t.Context(), recorded, q); err != nil {
		t.Fatal(err)
	}
	checkClusterScanBound(
		t,
		map[string]*pgxpool.Pool{clusterCustomPlan: pool, clusterGenericPlan: genericPlanPool(t, pool)},
		recorded,
		5,
	)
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
	if len(got) != len(wanted) {
		t.Fatalf("pages=%v, want %v", got, wanted)
	}
	for i, seq := range got {
		if seq != wanted[len(wanted)-1-i] {
			t.Fatalf("page order=%v, want reverse of %v", got, wanted)
		}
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

func TestClusterEventHistoryScanBounds(t *testing.T) {
	t.Parallel()
	f := seedClusterHistory(t)
	t.Run("pages and facets", f.checkPagesAndFacets)
	t.Run("live from first publication", f.checkInitialPublication)
	t.Run("search across history", f.checkSearchAcrossHistory)
	t.Run("assignment and publication parity", f.checkAssignmentParity)
	t.Run("10000 related builds and deployments", f.checkRelatedFanout)
}

type clusterHistoryFixture struct {
	pool                                     *pgxpool.Pool
	cluster, other, quiet, deployment, build uuid.UUID
	firstSeq, lastPosition, selectedKeys     int64
	base                                     Query
	pools                                    map[string]*pgxpool.Pool
}

func seedClusterHistory(t *testing.T) clusterHistoryFixture {
	t.Helper()

	pool := dbtest.NewPool(t)
	cluster, other, quiet := uuid.New(), uuid.New(), uuid.New()
	// A large selected history must not be enumerated before returning a page, capped count or live
	// batch. Both newer and older unrelated history keep a globally ordered scan from passing by luck.
	for _, target := range []uuid.UUID{other, cluster, other} {
		if _, err := pool.Exec(t.Context(), `INSERT INTO events
(type,producer_type,producer_id,subject_type,subject_id,message,reason,request_id,occurred_at)
SELECT 'cluster.degraded','agent',
       CASE WHEN g % 3 = 0 THEN $2::uuid ELSE $1::uuid END,
       'cluster', CASE WHEN g % 3 = 1 THEN $2::uuid ELSE $1::uuid END,
       CASE WHEN g = 1 THEN 'upstream registry first' ELSE 'upstream registry unavailable' END,
       CASE WHEN g <= 10 THEN 'unavailable-' || g ELSE 'unavailable' END,
    CASE WHEN g = 1 THEN 'first' END,
       '2026-01-01'::timestamptz + g * interval '1 second'
FROM generate_series(1,50000) g`, target, other); err != nil {
			t.Fatal(err)
		}
	}
	// Real deployment/build relationships exercise the other scope indexes, including a deployment
	// with a long history of reports from a different cluster. These rows deliberately have no org
	// labels: cluster membership is determined by the relationship, not duplicated event metadata.
	deployment, build := uuid.New(), uuid.New()
	seedClusterAssignments(t, pool, cluster, deployment, build)

	if _, err := pool.Exec(t.Context(), `INSERT INTO events
(type,producer_type,producer_id,deployment_id,subject_type,subject_id,message,reason,occurred_at)
SELECT CASE WHEN kind = 2 THEN 'build.created' ELSE 'deployment.created' END,
       CASE WHEN kind = 3 THEN 'agent' ELSE 'api' END::producer_type,
       CASE WHEN kind = 3 THEN $3::uuid END,
       CASE WHEN kind <> 2 THEN $1::uuid END,
       CASE WHEN kind = 2 THEN 'build' ELSE 'deployment' END,
       CASE WHEN kind = 2 THEN $2::uuid ELSE $1::uuid END,
       'registry operation', 'unavailable', '2026-01-01'::timestamptz + g * interval '1 second'
FROM generate_series(1,50000) g CROSS JOIN generate_series(1,3) kind`, deployment, build, other); err != nil {
		t.Fatal(err)
	}
	// Deliberately reverse publication order: a stream must use its publication cursor, not seq.
	if _, err := pool.Exec(t.Context(), `WITH published AS (
SELECT seq, row_number() OVER (ORDER BY seq DESC) AS position FROM events
) UPDATE events e SET stream_position = p.position FROM published p WHERE e.seq = p.seq`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), "ANALYZE events; ANALYZE event_clusters"); err != nil {
		t.Fatal(err)
	}
	pools := map[string]*pgxpool.Pool{clusterCustomPlan: pool, clusterGenericPlan: genericPlanPool(t, pool)}
	var firstSeq, lastPosition int64
	if err := pool.QueryRow(t.Context(), `SELECT min(seq),max(stream_position) FROM events
WHERE producer_id = $1 OR (subject_type = 'cluster' AND subject_id = $1)`, cluster).
		Scan(&firstSeq, &lastPosition); err != nil {
		t.Fatal(err)
	}
	var selectedKeys int64
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM event_clusters WHERE cluster_id=$1", cluster).
		Scan(&selectedKeys); err != nil {
		t.Fatal(err)
	}
	base := Query{ClusterID: &cluster, Limit: 5, Filter: Filter{Query: "REGISTRY"}}
	return clusterHistoryFixture{
		pool:         pool,
		cluster:      cluster,
		other:        other,
		quiet:        quiet,
		deployment:   deployment,
		build:        build,
		firstSeq:     firstSeq,
		lastPosition: lastPosition,
		selectedKeys: selectedKeys,
		base:         base,
		pools:        pools,
	}
}

func (f clusterHistoryFixture) checkPagesAndFacets(t *testing.T) {
	t.Helper()

	at := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		cluster    uuid.UUID
		before     int64
		after      *int64
		stream     bool
		start, end *time.Time
		want       int
	}{
		{name: "large selected history", cluster: f.cluster, want: 5},
		{name: "zero publication history and facets", cluster: f.cluster, after: new(int64(0)), want: 5},
		{name: "early positive publication history and facets", cluster: f.cluster, after: new(int64(1)), want: 5},
		{name: "deep page", cluster: f.cluster, before: f.firstSeq + 10, want: 5},
		{name: "cursor and time window", cluster: f.cluster, before: f.firstSeq + 10,
			start: new(at.Add(6 * time.Second)), end: new(at.Add(11 * time.Second)), want: 5},
		{name: "live after old history", cluster: f.cluster, stream: true, after: new(f.lastPosition - 10), want: 5},
		{name: "quiet history", cluster: f.quiet},
		{name: "quiet live", cluster: f.quiet, stream: true, after: new(int64(0))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := f.base
			q.ClusterID, q.BeforeSeq, q.AfterPosition, q.Stream = &tc.cluster, tc.before, tc.after, tc.stream
			q.Start, q.End = tc.start, tc.end
			recorded := &clusterRecordingDB{DBTX: f.pool}
			rows, err := List(t.Context(), recorded, q)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != tc.want {
				t.Fatalf("List returned %d, want %d", len(rows), tc.want)
			}
			for i, row := range rows {
				related := row.ProducerID != nil && *row.ProducerID == f.cluster
				if row.DeploymentID != nil && row.ProducerType != genDb.ProducerTypeAgent {
					related = related || *row.DeploymentID == f.deployment
				}
				if row.SubjectID != nil && row.SubjectType != nil {
					switch *row.SubjectType {
					case "cluster":
						related = related || *row.SubjectID == f.cluster
					case "build":
						related = related || *row.SubjectID == f.build
					}
				}
				if !related {
					t.Fatalf("unrelated event: %v", row)
				}
				if tc.stream && *row.StreamPosition <= *tc.after {
					t.Fatalf("stream replayed %v", row)
				}
				if i > 0 {
					previous := rows[i-1]
					if tc.stream {
						if *previous.StreamPosition >= *row.StreamPosition {
							t.Fatal("stream is out of publication order")
						}
					} else if previous.Seq <= row.Seq {
						t.Fatal("page is out of seq order")
					}
				}
			}
			checkClusterScanBound(t, f.pools, recorded, tc.want)
			count, err := Count(t.Context(), recorded, q)
			if err != nil {
				t.Fatal(err)
			}
			if count != int64(tc.want) {
				t.Fatalf("capped count=%d, want %d", count, tc.want)
			}
			checkClusterScanBound(t, f.pools, recorded, 1)
			facets, err := Facets(t.Context(), recorded, q)
			if err != nil {
				t.Fatal(err)
			}
			types := int64(0)
			for _, facet := range facets {
				if facet.Key == eventTypeFacet {
					types += facet.Count
				}
			}
			if types != int64(tc.want) {
				t.Fatalf("facet sample=%d, want %d", types, tc.want)
			}
			if tc.name == "live after old history" {
				checkPublicationHistoryBound(t, f.pools, recorded, len(facets), f.selectedKeys)
				assertPublicationHistoryFacets(t, f.pool, q, facets)
			} else {
				checkClusterScanBound(t, f.pools, recorded, len(facets))
			}
		})
	}
}

func (f clusterHistoryFixture) checkInitialPublication(t *testing.T) {
	t.Helper()

	q := f.base
	q.Stream = true
	q.AfterPosition = new(int64(0))
	recorded := &clusterRecordingDB{DBTX: f.pool}
	rows, err := List(t.Context(), recorded, q)
	if err != nil || len(rows) != 5 {
		t.Fatalf("initial stream returned %d: %v", len(rows), err)
	}
	checkClusterScanBound(t, f.pools, recorded, 5)
	count, err := Count(t.Context(), recorded, q)
	if err != nil || count != 5 {
		t.Fatalf("initial publication count=%d: %v", count, err)
	}
	checkClusterScanBound(t, f.pools, recorded, 1)
}

func (f clusterHistoryFixture) checkSearchAcrossHistory(t *testing.T) {
	t.Helper()

	// Filtering must precede every relationship's local limit, including for facets and streams.
	rare := f.base
	rare.Filter.Query = "registry first"
	for _, stream := range []bool{false, true} {
		rare.Stream = stream
		rows, err := List(t.Context(), f.pool, rare)
		if err != nil || len(rows) != 1 || rows[0].Seq != f.firstSeq {
			t.Fatalf("rare search (stream=%v) returned %v: %v", stream, rows, err)
		}
		count, err := Count(t.Context(), f.pool, rare)
		if err != nil || count != 1 {
			t.Fatalf("rare count=%d: %v", count, err)
		}
		facets, err := Facets(t.Context(), f.pool, rare)
		if err != nil {
			t.Fatal(err)
		}
		sampled := int64(0)
		for _, facet := range facets {
			if facet.Key == eventTypeFacet {
				sampled += facet.Count
			}
		}
		if sampled != 1 {
			t.Fatalf("rare facet sample=%d, want 1", sampled)
		}
	}
}

func (f clusterHistoryFixture) checkAssignmentParity(t *testing.T) {
	t.Helper()

	probeBuild, probeDeployment := uuid.New(), uuid.New()
	if _, err := f.pool.Exec(t.Context(), `WITH other_cluster AS (
 INSERT INTO clusters(id,name,region,provider,is_active,is_default)
 VALUES ($1,'other','test-region','kubernetes',true,false) RETURNING id
), probe AS (
 INSERT INTO builds(id,resource_id,status,source_type,source_key,source_size,dockerfile_path,
    image_repository,platform,requested_by_audit_id)
 SELECT $2,resource_id,'awaiting_upload',source_type,'scope-probe',source_size,dockerfile_path,
    image_repository,platform,requested_by_audit_id
 FROM builds WHERE id=$3 RETURNING id
)
INSERT INTO events(type,producer_type,producer_id,subject_type,subject_id)
SELECT 'scope.probe','api',producer,'build',probe.id FROM probe
CROSS JOIN (VALUES(NULL::uuid),($4::uuid)) p(producer)`, f.other, probeBuild, f.build, f.cluster); err != nil {
		t.Fatal(err)
	}
	// Publish before assignment, so adding a membership must retain the event's publication position.
	if _, err := f.pool.Exec(t.Context(), `WITH boundary AS(SELECT max(stream_position) position FROM events),
published AS(SELECT seq,
    (SELECT position FROM boundary)+row_number()OVER(ORDER BY seq) position FROM events
    WHERE type='scope.probe')
UPDATE events e SET stream_position=p.position FROM published p WHERE e.seq=p.seq`); err != nil {
		t.Fatal(err)
	}
	f.checkProbeMembership(t)
	for _, target := range []uuid.UUID{f.cluster, f.other} {
		if _, err := f.pool.Exec(
			t.Context(),
			"UPDATE builds SET cluster_id=$1 WHERE id=$2",
			target,
			probeBuild,
		); err != nil {
			t.Fatal(err)
		}
		f.checkProbeMembership(t)
	}
	// An event inserted during reassignment must wait, then index the committed assignment.
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if rollbackErr := tx.Rollback(t.Context()); rollbackErr != nil && !errors.Is(rollbackErr, pgx.ErrTxClosed) {
			t.Error(rollbackErr)
		}
	}()
	if _, err = tx.Exec(
		t.Context(),
		"UPDATE builds SET cluster_id=$1 WHERE id=$2",
		f.cluster,
		probeBuild,
	); err != nil {
		t.Fatal(err)
	}
	pids := make(chan uint32, 1)
	errs := make(chan error, 1)
	go func() {
		conn, acquireErr := f.pool.Acquire(t.Context())
		if acquireErr != nil {
			errs <- acquireErr
			pids <- 0
			return
		}
		defer conn.Release()
		pids <- conn.Conn().PgConn().PID()
		_, insertErr := conn.Exec(t.Context(), `INSERT INTO events(type,producer_type,subject_type,subject_id)
VALUES('scope.probe','api','build',$1)`, probeBuild)
		errs <- insertErr
	}()
	pid := <-pids
	if pid == 0 {
		t.Fatal(<-errs)
	}
	waiting := false
	deadline := time.Now().Add(5 * time.Second)
	for !waiting && time.Now().Before(deadline) {
		if err = f.pool.QueryRow(t.Context(), "SELECT EXISTS(SELECT 1 FROM pg_locks WHERE pid=$1 AND NOT granted)", pid).
			Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if !waiting {
			time.Sleep(time.Millisecond)
		}
	}
	if !waiting {
		t.Fatal("event insertion did not serialize with reassignment")
	}
	if err = tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err = <-errs; err != nil {
		t.Fatal(err)
	}
	f.checkProbeMembership(t)
	if _, err = f.pool.Exec(t.Context(), `WITH request AS (
 INSERT INTO deployment_requests(id,resource_id,environment_id,spec,spec_version,trigger,
    requested_by_audit_id)
 SELECT $1,resource_id,environment_id,spec,spec_version,'deploy',requested_by_audit_id
 FROM deployment_requests WHERE id=$2 RETURNING id
)
INSERT INTO events(type,producer_type,deployment_id)
SELECT 'scope.probe.deployment','api',id FROM request`, probeDeployment, f.deployment); err != nil {
		t.Fatal(err)
	}
	f.checkProbeMembership(t)
	if _, err = f.pool.Exec(
		t.Context(),
		`INSERT INTO deployment_region_results(deployment_id,cluster_id,region,outcome)
VALUES($1,$2,'test-region','running')`,
		probeDeployment,
		f.cluster,
	); err != nil {
		t.Fatal(err)
	}
	f.checkProbeMembership(t)
	var placement uuid.UUID
	if err = f.pool.QueryRow(t.Context(), `INSERT INTO placements(
 resource_id,environment_id,cluster_id,region,deployment_id,desired_spec)
SELECT resource_id,environment_id,$1,'test-region',id,
    '{}' FROM deployment_requests WHERE id=$2 RETURNING placements.id`,
		f.other, probeDeployment,
	).
		Scan(&placement); err != nil {
		t.Fatal(err)
	}
	f.checkProbeMembership(
		t,
	) // Placement overrides the same region's frozen result, rather than adding a second f.cluster.
	if _, err = f.pool.Exec(
		t.Context(),
		"UPDATE placements SET desired_deleted=true WHERE id=$1",
		placement,
	); err != nil {
		t.Fatal(err)
	}
	f.checkProbeMembership(t)
	if _, err = f.pool.Exec(
		t.Context(),
		"UPDATE placements SET pending_deployment_id=$1 WHERE id=$2",
		probeDeployment,
		placement,
	); err != nil {
		t.Fatal(err)
	}
	f.checkProbeMembership(t)
	if _, err = f.pool.Exec(t.Context(), "DELETE FROM placements WHERE id=$1", placement); err != nil {
		t.Fatal(err)
	}
	f.checkProbeMembership(t)
	if _, err = f.pool.Exec(
		t.Context(),
		"DELETE FROM deployment_region_results WHERE deployment_id=$1",
		probeDeployment,
	); err != nil {
		t.Fatal(err)
	}
	f.checkProbeMembership(t)
}

func (f clusterHistoryFixture) checkProbeMembership(t *testing.T) {
	t.Helper()
	for _, target := range []uuid.UUID{f.cluster, f.other} {
		wantRows, err := f.pool.Query(
			t.Context(),
			`SELECT e.seq FROM events e WHERE e.type LIKE 'scope.probe%' AND (
 (e.subject_type='cluster' AND e.subject_id=$1) OR e.producer_id=$1
 OR EXISTS(SELECT 1 FROM builds b WHERE e.subject_type='build' AND b.id=e.subject_id
    AND b.cluster_id=$1)
 OR EXISTS(SELECT 1 FROM deployment_regions dp WHERE dp.deployment_id=e.deployment_id
    AND dp.cluster_id=$1
           AND (e.producer_type<>'agent' OR e.producer_id=$1))) ORDER BY e.seq DESC`,
			target,
		)
		if err != nil {
			t.Fatal(err)
		}
		want, err := pgx.CollectRows(wantRows, pgx.RowTo[int64])
		if err != nil {
			t.Fatal(err)
		}
		q := Query{
			ClusterID: &target,
			Limit:     20,
			Filter:    Filter{Types: []string{"scope.probe", "scope.probe.deployment"}},
		}
		recorded := &clusterRecordingDB{DBTX: f.pool}
		rows, err := List(t.Context(), recorded, q)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != len(want) {
			t.Fatalf("scope=%s rows=%d want=%v", target, len(rows), want)
		}
		for i, row := range rows {
			if row.Seq != want[i] {
				t.Fatalf("scope=%s row=%d want=%d", target, row.Seq, want[i])
			}
		}
		checkClusterScanBound(t, f.pools, recorded, len(want))
		count, err := Count(t.Context(), recorded, q)
		if err != nil || count != int64(len(want)) {
			t.Fatalf("scope count=%d want=%d: %v", count, len(want), err)
		}
		checkClusterScanBound(t, f.pools, recorded, 1)
	}
}

func (f clusterHistoryFixture) checkRelatedFanout(t *testing.T) {
	t.Helper()

	var priorSeq int64
	if err := f.pool.QueryRow(t.Context(), "SELECT max(seq) FROM events").Scan(&priorSeq); err != nil {
		t.Fatal(err)
	}
	// One event per entity prevents a per-entity page limit from disguising relationship fanout.
	if _, err := f.pool.Exec(t.Context(), `WITH related_builds AS (
    INSERT INTO builds(resource_id,cluster_id,status,source_type,source_key,source_size,
                       dockerfile_path,image_repository,platform,requested_by_audit_id)
    SELECT b.resource_id,b.cluster_id,'running',b.source_type,'fanout-'||g,b.source_size,
           b.dockerfile_path,b.image_repository,b.platform,b.requested_by_audit_id
    FROM builds b CROSS JOIN generate_series(1,10000) g WHERE b.id = $1 RETURNING id
), related_deployments AS (
    INSERT INTO deployment_requests(resource_id,environment_id,spec,spec_version,trigger,
    requested_by_audit_id)
    SELECT d.resource_id,d.environment_id,d.spec,d.spec_version,'deploy',d.requested_by_audit_id
    FROM deployment_requests d CROSS JOIN generate_series(1,10000) g WHERE d.id = $2 RETURNING id
), related_regions AS (
    INSERT INTO deployment_region_results(deployment_id,cluster_id,region,outcome)
    SELECT id,$3,'test-region','running' FROM related_deployments RETURNING deployment_id
)
INSERT INTO events(type,producer_type,subject_type,subject_id,deployment_id,message,reason)
SELECT 'build.created','api'::producer_type,'build',id,NULL::uuid,'upstream registry unavailable',
       CASE WHEN row_number() OVER() <= 10 THEN 'fanout-' || row_number() OVER() ELSE '' END
    FROM related_builds
UNION ALL
SELECT 'deployment.created','api'::producer_type,'deployment',deployment_id,deployment_id,
    'upstream registry unavailable',
       CASE WHEN row_number() OVER() <= 10 THEN 'fanout-' || row_number() OVER() ELSE '' END
    FROM related_regions`,
		f.build, f.deployment, f.cluster,
	); err != nil {
		t.Fatal(err)
	}
	var first int64
	if err := f.pool.QueryRow(t.Context(), "SELECT min(seq) FROM events WHERE seq > $1", priorSeq).
		Scan(&first); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `WITH boundary AS (SELECT max(stream_position) AS position FROM events),
published AS (SELECT seq,
    (SELECT position FROM boundary) + row_number() OVER (ORDER BY seq DESC) AS position
              FROM events WHERE seq > $1)
UPDATE events e SET stream_position=p.position FROM published p WHERE e.seq=p.seq`, priorSeq); err != nil {
		t.Fatal(err)
	}
	for _, relation := range []string{
		eventTable, "event_clusters", "builds", "deployment_requests", "deployment_region_results",
	} {
		if _, err := f.pool.Exec(t.Context(), "ANALYZE "+relation); err != nil {
			t.Fatal(err)
		}
	}
	var position int64
	if err := f.pool.QueryRow(t.Context(), "SELECT max(stream_position) FROM events").Scan(&position); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(t.Context(), "SELECT count(*) FROM event_clusters WHERE cluster_id=$1", f.cluster).
		Scan(&f.selectedKeys); err != nil {
		t.Fatal(err)
	}
	f.checkFanoutPages(t, first, position)
	t.Run("tail history ignores growing unrelated history", func(t *testing.T) { f.checkUnrelatedGrowth(t, position) })
}

func (f clusterHistoryFixture) checkFanoutPages(t *testing.T, first, position int64) {
	t.Helper()

	for _, tc := range []struct {
		name   string
		before int64
		after  *int64
		stream bool
	}{
		{name: "history"}, {name: "zero publication history", after: new(int64(0))},
		{name: "zero publication live", after: new(int64(0)), stream: true},
		{name: "deep history", before: first + 10},
		{name: tailHistoryCase, after: new(position - 10)},
		{name: "tail live", after: new(position - 10), stream: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := f.base
			q.BeforeSeq, q.AfterPosition, q.Stream = tc.before, tc.after, tc.stream
			recorded := &clusterRecordingDB{DBTX: f.pool}
			rows, err := List(t.Context(), recorded, q)
			if err != nil || len(rows) != 5 {
				t.Fatalf("fanout list=%d: %v", len(rows), err)
			}
			for i, row := range rows {
				if tc.after != nil && (row.StreamPosition == nil || *row.StreamPosition <= *tc.after) {
					t.Fatal("publication cursor was ignored")
				}
				if tc.before > 0 && row.Seq >= tc.before {
					t.Fatal("seq cursor was ignored")
				}
				if i > 0 {
					if tc.stream {
						if *rows[i-1].StreamPosition >= *row.StreamPosition {
							t.Fatal("wrong publication order")
						}
					} else if rows[i-1].Seq <= row.Seq {
						t.Fatal("wrong history order")
					}
				}
			}
			if tc.name == tailHistoryCase {
				checkPublicationHistoryBound(t, f.pools, recorded, 5, f.selectedKeys)
			} else {
				checkClusterScanBound(t, f.pools, recorded, 5)
			}
			count, err := Count(t.Context(), recorded, q)
			if err != nil || count != 5 {
				t.Fatalf("fanout count=%d: %v", count, err)
			}
			checkClusterScanBound(t, f.pools, recorded, 1)
			facets, err := Facets(t.Context(), recorded, q)
			if err != nil {
				t.Fatal(err)
			}
			sampled := int64(0)
			for _, facet := range facets {
				if facet.Key == eventTypeFacet {
					sampled += facet.Count
				}
			}
			if sampled != 5 {
				t.Fatalf("fanout facet sample=%d, want 5", sampled)
			}
			if tc.name == tailHistoryCase || tc.name == "tail live" {
				checkPublicationHistoryBound(t, f.pools, recorded, len(facets), f.selectedKeys)
				assertPublicationHistoryFacets(t, f.pool, q, facets)
			} else {
				checkClusterScanBound(t, f.pools, recorded, len(facets))
			}
		})
	}
}

func (f clusterHistoryFixture) checkUnrelatedGrowth(t *testing.T, position int64) {
	t.Helper()

	q := f.base
	q.AfterPosition = new(position - 10)
	recorded := &clusterRecordingDB{DBTX: f.pool}
	before, err := List(t.Context(), recorded, q)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != 5 {
		t.Fatalf("before rows=%d want=5", len(before))
	}
	checkPublicationHistoryBound(t, f.pools, recorded, 5, f.selectedKeys)
	facets, err := Facets(t.Context(), recorded, q)
	if err != nil {
		t.Fatal(err)
	}
	assertPublicationHistoryFacets(t, f.pool, q, facets)
	checkPublicationHistoryBound(t, f.pools, recorded, len(facets), f.selectedKeys)
	if _, err = f.pool.Exec(
		t.Context(),
		`INSERT INTO events(type,producer_type,producer_id,message,stream_position)
SELECT 'build.created','agent',$1,'upstream registry unavailable',$2::bigint+g
FROM generate_series(1,10000) g`,
		f.other,
		position,
	); err != nil {
		t.Fatal(err)
	}
	if _, err = f.pool.Exec(t.Context(), "ANALYZE events; ANALYZE event_clusters"); err != nil {
		t.Fatal(err)
	}
	var afterKeys int64
	if err = f.pool.QueryRow(t.Context(), "SELECT count(*) FROM event_clusters WHERE cluster_id=$1", f.cluster).
		Scan(&afterKeys); err != nil {
		t.Fatal(err)
	}
	if afterKeys != f.selectedKeys {
		t.Fatalf("selected memberships changed: %d -> %d", f.selectedKeys, afterKeys)
	}
	after, err := List(t.Context(), recorded, q)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("history grew with unrelated data: %d -> %d", len(before), len(after))
	}
	for i, row := range after {
		if row.Seq != before[i].Seq {
			t.Fatalf("history changed: seq %d -> %d", before[i].Seq, row.Seq)
		}
	}
	checkPublicationHistoryBound(t, f.pools, recorded, 5, f.selectedKeys)
	current, err := Facets(t.Context(), recorded, q)
	if err != nil {
		t.Fatal(err)
	}
	assertPublicationHistoryFacets(t, f.pool, q, current)
	if !slices.Equal(current, facets) {
		t.Fatalf("facets changed with unrelated data: %v -> %v", facets, current)
	}
	checkPublicationHistoryBound(t, f.pools, recorded, len(current), f.selectedKeys)
	// The same selected-key budget and f.cluster index-condition checks apply before and
	// after growth. Plans may choose different selected-key orders as statistics change.
}

func seedClusterAssignments(t *testing.T, pool *pgxpool.Pool, cluster, deployment, build uuid.UUID) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `WITH owner AS (
    INSERT INTO users(email) VALUES ('cluster-scan@example.test') RETURNING id
), org AS (
    INSERT INTO organizations(name,created_by) SELECT 'scan',id FROM owner RETURNING id,created_by
), workspace AS (
    INSERT INTO workspaces(org_id,name,created_by) SELECT id,'scan',
    created_by FROM org RETURNING id,created_by
), resource AS (
    INSERT INTO resources(workspace_id,slug,name,type,description,created_by)
    SELECT id,'scan','scan','service','',created_by FROM workspace RETURNING id
), environment AS (
    INSERT INTO environments(workspace_id,slug,name,created_by)
    SELECT id,'test','test',created_by FROM workspace RETURNING id
), region AS (
    INSERT INTO regions(code) VALUES ('test-region') RETURNING code
), cluster AS (
    INSERT INTO clusters(id,name,region,provider,is_active,is_default)
    SELECT $1,'scan',code,'kubernetes',true,false FROM region RETURNING id,region
), requested AS (
    INSERT INTO audit_log(action,principal_type,credential_type)
    VALUES ('deployment.requested','system','none') RETURNING id
), build AS (
    INSERT INTO builds(id,resource_id,cluster_id,status,source_type,source_key,source_size,
                       dockerfile_path,image_repository,platform,requested_by_audit_id)
    SELECT $3,resource.id,cluster.id,'running','upload','scan-source',1,
           'Dockerfile','scan','linux/amd64',requested.id
    FROM resource CROSS JOIN cluster CROSS JOIN requested RETURNING id,requested_by_audit_id
), deployment AS (
    INSERT INTO deployment_requests(id,resource_id,environment_id,spec,spec_version,trigger,
    requested_by_audit_id,build_id)
    SELECT $2,resource.id,environment.id,'{"regions":{"test-region":{"minReplicas":1}}}',1,
    'deploy',build.requested_by_audit_id,build.id
    FROM resource CROSS JOIN environment CROSS JOIN build RETURNING id
)
INSERT INTO deployment_region_results(deployment_id,cluster_id,region,outcome)
SELECT deployment.id,cluster.id,cluster.region,'running' FROM deployment CROSS JOIN cluster`,
		cluster, deployment, build,
	); err != nil {
		t.Fatal(err)
	}
}

func TestClusterEventBlankReasonAndTypeIntersection(t *testing.T) {
	pool := dbtest.NewPool(t)
	cluster := uuid.New()
	if _, err := pool.Exec(t.Context(), `INSERT INTO events(seq,type,producer_type,producer_id,reason)
VALUES(10,'build.created','api',$1,''),(20,'build.created','api',$1,''),
      (30,'deployment.created','api',$1,''),(40,'deployment.created','api',$1,'skip')`, cluster); err != nil {
		t.Fatal(err)
	}
	if err := Publish(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	pools := map[string]*pgxpool.Pool{clusterCustomPlan: pool, clusterGenericPlan: genericPlanPool(t, pool)}
	for _, tc := range []struct {
		name           string
		types, filters []string
		limit          int32
		stream         bool
		want           []int64
	}{
		{name: "blank reasons", limit: 10, want: []int64{30, 20, 10}},
		{
			name:  "intersection",
			types: []string{BuildCreated, DeploymentCreated}, filters: []string{DeploymentCreated, "absent"},
			limit: 10, want: []int64{30},
		},
		{name: "empty intersection", types: []string{BuildCreated}, filters: []string{DeploymentCreated}, limit: 10},
		{
			name:  "merged history after filtering",
			types: []string{BuildCreated, DeploymentCreated, BuildCreated},
			limit: 2, want: []int64{30, 20},
		},
		{
			name:  "merged stream after filtering",
			types: []string{BuildCreated, DeploymentCreated},
			limit: 3, stream: true, want: []int64{10, 20, 30},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := Query{
				ClusterID: &cluster,
				Types:     tc.types,
				Stream:    tc.stream,
				Limit:     tc.limit,
				Filter:    Filter{Types: tc.filters, Reasons: []string{""}},
			}
			recorded := &clusterRecordingDB{DBTX: pool}
			entries, err := List(t.Context(), recorded, q)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != len(tc.want) {
				t.Fatalf("rows=%d want=%v", len(entries), tc.want)
			}
			for i, e := range entries {
				if e.Seq != tc.want[i] || e.Reason != "" {
					t.Fatalf("row=%v want seq=%d with blank reason", e, tc.want[i])
				}
			}
			// This executes the recorded SQL through named PREPARE in both plan modes. An empty
			// Go string must survive EXECUTE encoding as '', rather than changing the predicate to NULL.
			checkClusterScanBound(t, pools, recorded, len(tc.want))
			count, err := Count(t.Context(), recorded, q)
			if err != nil || count != int64(len(tc.want)) {
				t.Fatalf("count=%d want=%d: %v", count, len(tc.want), err)
			}
			checkClusterScanBound(t, pools, recorded, 1)
		})
	}
}

func TestClusterEventPublicationCursorRange(t *testing.T) {
	pool := dbtest.NewPool(t)
	cluster := uuid.New()
	if _, err := pool.Exec(t.Context(), `INSERT INTO events(seq,stream_position,type,producer_type,producer_id)
VALUES(10,-1,'cluster.degraded','api',$1),(20,0,'cluster.degraded','api',$1),
      (30,1,'cluster.degraded','api',$1),(40,NULL,'cluster.degraded','api',$1)`, cluster); err != nil {
		t.Fatal(err)
	}
	// Nonpositive positions are synthetic edge data. A negative cursor must retain its original
	// comparison semantics even though nonnegative cursors can use the positive partial index.
	pools := map[string]*pgxpool.Pool{clusterCustomPlan: pool, clusterGenericPlan: genericPlanPool(t, pool)}
	for _, tc := range []struct {
		after int64
		want  []int64
	}{
		{after: -2, want: []int64{30, 20, 10}},
		{after: -1, want: []int64{30, 20}},
		{after: 0, want: []int64{30}},
		{after: 1},
	} {
		t.Run(strconv.FormatInt(tc.after, 10), func(t *testing.T) {
			q := Query{ClusterID: &cluster, AfterPosition: &tc.after, Limit: 10}
			recorded := &clusterRecordingDB{DBTX: pool}
			rows, err := List(t.Context(), recorded, q)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != len(tc.want) {
				t.Fatalf("rows=%v want=%v", rows, tc.want)
			}
			for i, row := range rows {
				if row.Seq != tc.want[i] {
					t.Fatalf("seq=%d want=%d", row.Seq, tc.want[i])
				}
			}
			checkClusterScanBound(t, pools, recorded, len(tc.want))
			count, err := Count(t.Context(), recorded, q)
			if err != nil || count != int64(len(tc.want)) {
				t.Fatalf("count=%d want=%d: %v", count, len(tc.want), err)
			}
			checkClusterScanBound(t, pools, recorded, 1)
		})
	}
}

// Independent reference for these fixtures' cluster/publication/text scopes: sample newest seq,
// then aggregate every facet. All fixture search matches occur in message. This reference
// deliberately does not use the production SQL builder.
func assertPublicationHistoryFacets(t *testing.T, pool *pgxpool.Pool, q Query, got []Facet) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `WITH sample AS MATERIALIZED (
 SELECT e.type,e.data,e.reason,e.producer_type,e.resource_id FROM events e
 WHERE EXISTS(SELECT 1 FROM event_clusters k WHERE k.seq=e.seq AND k.cluster_id=$1)
   AND e.stream_position>$2 AND position(lower($3) IN lower(e.message))>0
 ORDER BY e.seq DESC LIMIT $4
)
SELECT f.key,f.value,count(*) FROM sample e LEFT JOIN resources r ON r.id=e.resource_id
CROSS JOIN LATERAL (VALUES ('type'::text,e.type),('severity',event_severity(e.type,e.data)),
 ('region',event_region(e.data)),('reason',e.reason),('producer',e.producer_type::text),
    ('resource',COALESCE(r.name,''))) f(key,value)
WHERE f.value<>'' GROUP BY f.key,f.value ORDER BY f.key,count(*) DESC,f.value`,
		*q.ClusterID, *q.AfterPosition, q.Filter.Query, q.Limit,
	)
	if err != nil {
		t.Fatal(err)
	}
	want, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Facet])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("newest-seq facets=%v want reference=%v", got, want)
	}
}

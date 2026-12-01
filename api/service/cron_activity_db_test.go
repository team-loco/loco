package service

import (
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const otherCronRegion = "eu-1"

var activityStart = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// insertRuns records n runs of the cron job in a region, step apart from first, each taking took;
// missed runs never start.
func (f *cronJobFixture) insertRuns(
	t *testing.T,
	cluster uuid.UUID,
	region, outcome string,
	first time.Time,
	step time.Duration,
	n int,
	took time.Duration,
) []uuid.UUID {
	t.Helper()
	rows, err := f.pool.Query(t.Context(), `
INSERT INTO cron_runs (resource_id, environment_id, cluster_id, region, job_uid, trigger, scheduled_at,
                       started_at, finished_at, outcome, missed_reason)
SELECT $1, $2, $3, $4, CASE WHEN $5 = 'missed' THEN NULL ELSE gen_random_uuid()::text END, 'schedule', at,
       CASE WHEN $5 = 'missed' THEN NULL ELSE at END,
       CASE WHEN $5 = 'missed' THEN NULL ELSE at + $8::interval END,
       $5::cron_run_outcome, CASE WHEN $5 = 'missed' THEN 'cluster_down'::cron_missed_reason END
FROM generate_series(0, $7 - 1) i, LATERAL (SELECT $6::timestamptz + i * $9::interval AS at) t
RETURNING id`, f.resourceID, f.envID, cluster, region, outcome, first, n, took, step)
	if err != nil {
		t.Fatalf("insert runs: %v", err)
	}
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err = rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

func (f *cronJobFixture) activity(t *testing.T, region string, buckets int32) *resourcev1.CronActivity {
	t.Helper()
	resp, err := f.resources.QueryCronActivity(f.ctx, &resourcev1.QueryCronActivityRequest{
		EnvironmentId: f.envID.String(), ResourceIds: []string{f.resourceID.String()}, Region: region,
		StartTime: timestamppb.New(activityStart), EndTime: timestamppb.New(activityStart.Add(10 * time.Hour)),
		BucketCount: buckets,
	})
	if err != nil {
		t.Fatalf("query cron activity: %v", err)
	}
	if len(resp.GetCrons()) != 1 {
		t.Fatalf("crons = %v, want the cron job", resp.GetCrons())
	}
	return resp.GetCrons()[0]
}

func TestCronActivityCountsEveryRunOfTheWindow(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	succeeded := f.insertRuns(
		t,
		f.clusterID,
		testRegion,
		"succeeded",
		activityStart,
		150*time.Second,
		240,
		10*time.Second,
	)
	if _, err := f.pool.Exec(t.Context(), `
INSERT INTO cron_run_attempts (run_id, pod_uid, pod_name) VALUES ($1, 'a', 'a'), ($1, 'b', 'b')`,
		succeeded[13]); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `UPDATE cron_runs SET finished_at = started_at + interval '100 seconds'
WHERE id = $1`, succeeded[7]); err != nil {
		t.Fatal(err)
	}
	f.insertRuns(
		t,
		f.otherCluster,
		otherCronRegion,
		"failed",
		activityStart.Add(3*time.Hour),
		time.Minute,
		5,
		20*time.Second,
	)
	f.insertRuns(t, f.otherCluster, otherCronRegion, "missed", activityStart.Add(5*time.Hour), time.Minute, 3, 0)
	timedOut := f.insertRuns(
		t,
		f.otherCluster,
		otherCronRegion,
		"timed_out",
		activityStart.Add(9*time.Hour+30*time.Second),
		time.Minute,
		1,
		5*time.Minute,
	)
	f.insertRuns(
		t,
		f.otherCluster,
		otherCronRegion,
		"failed",
		activityStart.Add(-time.Minute),
		time.Minute,
		1,
		time.Second,
	)
	newest := f.insertRuns(
		t,
		f.otherCluster,
		otherCronRegion,
		"failed",
		activityStart.Add(10*time.Hour),
		time.Minute,
		1,
		time.Second,
	)

	got := f.activity(t, "", 10)
	stats := got.GetStats()
	want := &deploymentv1.CronRunCounts{Succeeded: 240, Retried: 1, Failed: 5, TimedOut: 1, Missed: 3}
	if counts := stats.GetCounts(); !proto.Equal(counts, want) {
		t.Fatalf("window counts = %v, want %v", counts, want)
	}
	if rate := stats.GetSuccessRate(); math.Abs(rate-240.0/246.0) > 1e-9 {
		t.Fatalf("success rate = %v, want 240 of 246", rate)
	}
	if stats.GetMedianDuration().AsDuration() != 10*time.Second {
		t.Fatalf("median = %s, want 10s", stats.GetMedianDuration().AsDuration())
	}
	if stats.GetLongestRun().GetId() != timedOut[0].String() {
		t.Fatalf("longest run = %v, want the five-minute timed-out run", stats.GetLongestRun())
	}

	buckets := map[int32]*deploymentv1.CronRunBucket{}
	for _, bucket := range got.GetBuckets() {
		buckets[bucket.GetIndex()] = bucket
	}
	if len(buckets) != 10 {
		t.Fatalf("buckets = %d, want 10", len(buckets))
	}
	if first := buckets[0]; first.GetCounts().GetSucceeded() != 24 ||
		first.GetLongestDuration().AsDuration() != 100*time.Second ||
		first.GetWorstRun().GetId() != succeeded[13].String() {
		t.Fatalf("first bucket = %v, want 24 runs, the 100s run longest and the retried run worst", first)
	}
	if failing := buckets[3]; failing.GetCounts().GetFailed() != 5 ||
		failing.GetWorstRun().GetOutcome() != deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_FAILED {
		t.Fatalf("fourth bucket = %v, want five failed runs and a failed one worst", failing)
	}
	if missed := buckets[5]; missed.GetCounts().GetMissed() != 3 || missed.GetCounts().GetSucceeded() != 24 {
		t.Fatalf("sixth bucket = %v, want three missed among 24 succeeded", missed)
	}
	if got.GetLastFinishedRun().GetId() != newest[0].String() {
		t.Fatalf("last finished run = %v, want the newest run, past the window", got.GetLastFinishedRun())
	}
	if len(got.GetNextRuns()) == 0 || !got.GetNextRuns()[0].AsTime().After(time.Now().Add(-time.Minute)) {
		t.Fatalf("next runs = %v, want the coming scheduled times", got.GetNextRuns())
	}

	if last := f.activity(t, testRegion, 10).GetLastFinishedRun(); last.GetId() != newest[0].String() {
		t.Fatalf("last finished run with a %s filter = %v, want the newer %s run", testRegion, last, otherCronRegion)
	}
	other := f.activity(t, otherCronRegion, 10).GetStats().GetCounts()
	if other.GetSucceeded() != 0 || other.GetFailed() != 5 || other.GetMissed() != 3 {
		t.Fatalf("%s counts = %v, want only its runs", otherCronRegion, other)
	}
}

func TestCronActivityBucketMedianIsTheMiddleFinishedRun(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	for i, took := range []time.Duration{time.Minute, 2 * time.Minute, 10 * time.Minute} {
		at := activityStart.Add(time.Duration(i) * 10 * time.Minute)
		f.insertRuns(t, f.clusterID, testRegion, "succeeded", at, 0, 1, took)
	}
	f.insertRuns(t, f.clusterID, testRegion, "canceled", activityStart.Add(30*time.Minute), 0, 1, 30*time.Minute)

	buckets := f.activity(t, "", 10).GetBuckets()
	if len(buckets) != 1 {
		t.Fatalf("buckets = %v, want one", buckets)
	}
	bucket := buckets[0]
	if median := bucket.GetMedianDuration().AsDuration(); median != 2*time.Minute {
		t.Fatalf("median = %s, want 2m from the finished runs alone", median)
	}
	if longest := bucket.GetLongestDuration().AsDuration(); longest != 30*time.Minute {
		t.Fatalf("longest = %s, want the 30m canceled run", longest)
	}
}

func TestCronActivityBucketWithOnlyARunningRunUsesItsDuration(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	running := f.insertRuns(t, f.clusterID, testRegion, "running", activityStart.Add(5*time.Hour), 0, 1, 0)
	unfinish := `UPDATE cron_runs SET finished_at = NULL WHERE id = $1`
	if _, err := f.pool.Exec(t.Context(), unfinish, running[0]); err != nil {
		t.Fatal(err)
	}

	buckets := f.activity(t, "", 10).GetBuckets()
	if len(buckets) != 1 {
		t.Fatalf("buckets = %v, want one", buckets)
	}
	bucket := buckets[0]
	median, longest := bucket.GetMedianDuration().AsDuration(), bucket.GetLongestDuration().AsDuration()
	if median <= 0 || median != longest {
		t.Fatalf("median = %s, longest = %s, want the running run's duration for both", median, longest)
	}
}

func TestCronActivityLeavesOutCronJobsTheCallerCannotRead(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	query := func(scopes ...genDb.EntityScope) []*resourcev1.CronActivity {
		t.Helper()
		ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{
			UserID:    f.userID,
			Scopes:    scopes,
			ActorType: genDb.DeploymentActorTypeUser,
			Method:    genDb.DeploymentMethodWeb,
		})
		resp, err := f.resources.QueryCronActivity(ctx, &resourcev1.QueryCronActivityRequest{
			EnvironmentId: f.envID.String(), ResourceIds: []string{f.resourceID.String()},
			StartTime: timestamppb.New(activityStart), EndTime: timestamppb.New(activityStart.Add(time.Hour)),
			BucketCount: 1,
		})
		if err != nil {
			t.Fatalf("query cron activity: %v", err)
		}
		return resp.GetCrons()
	}
	if got := query(); len(got) != 0 {
		t.Fatalf("crons without a grant = %v, want none", got)
	}
	if got := query(
		genDb.EntityScope{EntityType: genDb.EntityTypeResource, EntityID: uuid.New(), Scope: genDb.ScopeRead},
	); len(
		got,
	) != 0 {
		t.Fatalf("crons with another resource's grant = %v, want none", got)
	}
	if got := query(
		genDb.EntityScope{EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeRead},
	); len(
		got,
	) != 1 {
		t.Fatalf("crons with the resource's read grant = %v, want the cron job", got)
	}
	if got := query(f.workspaceScopes...); len(got) != 1 {
		t.Fatalf("crons with the workspace's grant = %v, want the cron job", got)
	}
}

func TestCronActivityNamesWhoPausedTheJob(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	setPaused := func(paused bool) {
		t.Helper()
		if _, err := f.resources.SetCronPaused(f.ctx, &resourcev1.SetCronPausedRequest{
			ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(), Paused: paused,
		}); err != nil {
			t.Fatalf("set paused %v: %v", paused, err)
		}
	}
	if got := f.activity(t, "", 1); got.GetPause() != nil {
		t.Fatalf("pause of a running job = %v, want none", got.GetPause())
	}
	before := time.Now().Add(-time.Minute)
	setPaused(true)
	got := f.activity(t, "", 1)
	pause := got.GetPause()
	if pause.GetPausedBy().GetType() != string(genDb.PrincipalTypeUser) || !pause.GetPausedAt().AsTime().After(before) {
		t.Fatalf("pause = %v, want a user just now", pause)
	}
	if len(got.GetNextRuns()) != 0 {
		t.Fatalf("next runs while paused = %v, want none", got.GetNextRuns())
	}
	f.updateSettings(t, func(spec *resourcev1.CronSpec) { spec.TimeoutSeconds = new(int32(60)) })
	if again := f.activity(t, "", 1).GetPause(); !again.GetPausedAt().AsTime().Equal(pause.GetPausedAt().AsTime()) {
		t.Fatalf("pause after a settings edit = %v, want the first pause %v", again, pause)
	}
	setPaused(false)
	if got := f.activity(t, "", 1); got.GetPause() != nil || len(got.GetNextRuns()) == 0 {
		t.Fatalf("after resuming: pause = %v, next runs = %d, want no pause and the coming times",
			got.GetPause(), len(got.GetNextRuns()))
	}
	f.updateSettings(t, func(spec *resourcev1.CronSpec) { spec.Paused = true })
	if got := f.activity(t, "", 1).GetPause(); got.GetPausedBy().GetType() != string(genDb.PrincipalTypeUser) ||
		!got.GetPausedAt().AsTime().After(pause.GetPausedAt().AsTime()) {
		t.Fatalf("pause through a settings edit = %v, want a user after the first pause", got)
	}
}

func TestCronActivityNextRunsFollowTheRegionsPlacedSchedule(t *testing.T) {
	t.Parallel()
	f := newCronJobFixture(t)
	if _, err := f.pool.Exec(t.Context(), `
WITH daily AS (
    INSERT INTO deployments (id, resource_id, status, environment_id, spec, spec_version, trigger,
                             requested_by_audit_id)
    SELECT uuidv7(), resource_id, status, environment_id, jsonb_set(spec, '{schedule}', '"0 0 * * *"'), spec_version,
           trigger, requested_by_audit_id
    FROM deployments WHERE resource_id = $1 AND environment_id = $2
    ORDER BY created_at DESC LIMIT 1
    RETURNING id
)
INSERT INTO placements (resource_id, cluster_id, region, deployment_id, environment_id, desired_spec)
SELECT $1, $3, $4, daily.id, $2, '{}' FROM daily`, f.resourceID, f.envID, f.otherCluster, otherCronRegion); err != nil {
		t.Fatalf("place a daily version in %s: %v", otherCronRegion, err)
	}
	gaps := func(region string) (int, time.Duration) {
		t.Helper()
		next := f.activity(t, region, 1).GetNextRuns()
		if len(next) < 2 {
			t.Fatalf("next runs in %q = %v, want several", region, next)
		}
		return len(next), next[1].AsTime().Sub(next[0].AsTime())
	}
	if n, gap := gaps(testRegion); n != 288 || gap != 5*time.Minute {
		t.Fatalf("%s: %d next runs %s apart, want 288 five minutes apart", testRegion, n, gap)
	}
	if n, gap := gaps(otherCronRegion); n != minNextCronRuns || gap != 24*time.Hour {
		t.Fatalf("%s: %d next runs %s apart, want the next three midnights", otherCronRegion, n, gap)
	}
	if n, _ := gaps(""); n != 288 {
		t.Fatalf("every region: %d next runs, want 288 with the midnight runs merged", n)
	}
}

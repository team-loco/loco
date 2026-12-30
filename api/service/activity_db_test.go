package service

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"buf.build/go/protovalidate"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
	activityv1 "github.com/team-loco/loco/gen/go/loco/activity/v1"
)

const (
	kindDeployment = activityv1.ActivityKind_ACTIVITY_KIND_DEPLOYMENT
	kindBuild      = activityv1.ActivityKind_ACTIVITY_KIND_BUILD
	kindJobRun     = activityv1.ActivityKind_ACTIVITY_KIND_JOB_RUN
	stateProgress  = activityv1.ActivityState_ACTIVITY_STATE_IN_PROGRESS
	stateSucceeded = activityv1.ActivityState_ACTIVITY_STATE_SUCCEEDED
	stateFailed    = activityv1.ActivityState_ACTIVITY_STATE_FAILED
	stateOther     = activityv1.ActivityState_ACTIVITY_STATE_OTHER
)

// activityFixture holds deployments of f.resourceID, builds of web and runs of worker, plus
// events the reads leave out: one of a resource the readers cannot read, one before the window,
// one at its end and one in another environment.
type activityFixture struct {
	bucketsFixture
	// The listed events, newest first.
	run, build, deployment, missed, degraded, hiddenDeployment uuid.UUID
}

func newActivityFixture(t *testing.T) activityFixture {
	t.Helper()
	f := activityFixture{bucketsFixture: newBucketsFixture(t)}
	f.missed = f.insertRun(t, f.worker, f.envID, "missed", bucketsBase.Add(5*time.Minute))
	f.degraded = f.seed(t, f.resourceID, genDb.DeploymentStatusDegraded, bucketsBase.Add(20*time.Minute), "nginx:0")
	f.deployment = f.seed(t, f.resourceID, genDb.DeploymentStatusRunning, bucketsBase.Add(time.Hour), "nginx:1")
	f.hiddenDeployment = f.seed(t, f.hidden, genDb.DeploymentStatusRunning, bucketsBase.Add(70*time.Minute), "hidden:1")
	f.build = f.insertBuild(t, f.web, f.envID, "failed", bucketsBase.Add(2*time.Hour))
	f.run = f.insertRun(t, f.worker, f.envID, "succeeded", bucketsBase.Add(3*time.Hour))
	f.seed(t, f.resourceID, genDb.DeploymentStatusRunning, bucketsBase.Add(-time.Microsecond), "nginx:early")
	f.insertBuild(t, f.web, f.envID, "running", bucketsBase.Add(activityWindowLength))
	staging := f.addStagingEnvironment(t)
	f.insertRun(t, f.worker, staging, "failed", bucketsBase.Add(time.Hour))
	return f
}

const activityWindowLength = 4 * time.Hour

func (f activityFixture) insertBuild(
	t *testing.T,
	resourceID, environmentID uuid.UUID,
	status string,
	at time.Time,
) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	if _, err := f.pool.Exec(t.Context(), `
INSERT INTO builds (platform, id, resource_id, origin_environment_id, status, source_type, source_key, source_size,
                    image_repository, image_digest, requested_by_audit_id, created_at, git_commit)
VALUES ('linux/amd64', $1, $2, $3, $4::build_status, 'upload', $7, 1, 'registry.test/app',
        CASE WHEN $4 = 'succeeded' THEN 'sha256:' || md5($7) END, $5, $6, 'abc1234')`,
		id, resourceID, environmentID, status, f.requestedBy, at, id.String()); err != nil {
		t.Fatalf("insert build: %v", err)
	}
	return id
}

func (f activityFixture) insertRun(
	t *testing.T,
	resourceID, environmentID uuid.UUID,
	outcome string,
	at time.Time,
) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := f.pool.QueryRow(t.Context(), `
INSERT INTO job_runs (resource_id, environment_id, cluster_id, region, job_uid, trigger, scheduled_at, outcome,
                      missed_reason)
VALUES ($1, $2, $3, $4, CASE WHEN $5 = 'missed' THEN NULL ELSE gen_random_uuid()::text END, 'schedule', $6,
        $5::job_run_outcome, CASE WHEN $5 = 'missed' THEN 'cluster_down'::job_missed_reason END)
RETURNING id`, resourceID, environmentID, f.clusterID, testRegion, outcome, at).Scan(&id); err != nil {
		t.Fatalf("insert run: %v", err)
	}
	return id
}

func (f activityFixture) workspaceReaders() []genDb.EntityScope {
	return []genDb.EntityScope{{EntityType: genDb.EntityTypeWorkspace, EntityID: f.workspaceID, Scope: genDb.ScopeRead}}
}

func (f activityFixture) list(
	t *testing.T,
	req *activityv1.ListActivityRequest,
	scopes []genDb.EntityScope,
) *activityv1.ListActivityResponse {
	t.Helper()
	req.WorkspaceId = f.workspaceID.String()
	req.EnvironmentId = f.envID.String()
	req.StartTime = timestamppb.New(bucketsBase)
	req.EndTime = timestamppb.New(bucketsBase.Add(activityWindowLength))
	if err := protovalidate.Validate(req); err != nil {
		t.Fatalf("invalid request: %v", err)
	}
	ctx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{Scopes: scopes})
	resp, err := NewActivityServer(f.pool, f.queries).ListActivity(ctx, req)
	if err != nil {
		t.Fatalf("list activity: %v", err)
	}
	return resp
}

func eventID(event *activityv1.ActivityEvent) uuid.UUID {
	switch detail := event.GetDetail().(type) {
	case *activityv1.ActivityEvent_Deployment:
		return uuid.MustParse(detail.Deployment.GetId())
	case *activityv1.ActivityEvent_Build:
		return uuid.MustParse(detail.Build.GetId())
	case *activityv1.ActivityEvent_JobRun:
		return uuid.MustParse(detail.JobRun.GetId())
	}
	return uuid.Nil
}

func eventIDs(events []*activityv1.ActivityEvent) []uuid.UUID {
	ids := make([]uuid.UUID, len(events))
	for i, event := range events {
		ids[i] = eventID(event)
	}
	return ids
}

func TestListActivityMergesKindsNewestFirst(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	resp := f.list(t, &activityv1.ListActivityRequest{IncludeTotalCount: true}, f.readers())
	want := []uuid.UUID{f.run, f.build, f.deployment, f.degraded, f.missed}
	if got := eventIDs(resp.GetEvents()); !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	if resp.GetTotalCount() != int32(len(want)) || resp.GetNextPageToken() != "" {
		t.Errorf("total %d, token %q", resp.GetTotalCount(), resp.GetNextPageToken())
	}
	wantStates := []activityv1.ActivityState{stateSucceeded, stateFailed, stateSucceeded, stateFailed, stateOther}
	for i, event := range resp.GetEvents() {
		if event.GetState() != wantStates[i] {
			t.Errorf("event %d state = %v, want %v", i, event.GetState(), wantStates[i])
		}
	}
	run := resp.GetEvents()[0]
	if !run.GetAt().AsTime().Equal(bucketsBase.Add(3*time.Hour)) || run.GetJobRun().GetResourceName() != "mailer" {
		t.Errorf("run event = %v", run)
	}
	build := resp.GetEvents()[1].GetBuild()
	if build.GetResourceId() != f.web.String() || build.GetGitCommit() != "abc1234" {
		t.Errorf("build = %v", build)
	}
	deployment := resp.GetEvents()[2].GetDeployment()
	if deployment.GetResourceName() != f.name || deployment.GetSpec() != nil {
		t.Errorf("deployment is not the summary view: %v", deployment)
	}
	if len(deployment.GetPlacements()) != 1 || deployment.GetPlacements()[0].GetRegion() != testRegion {
		t.Errorf("deployment placements = %v", deployment.GetPlacements())
	}
}

func TestListActivityFiltersKindsAndStates(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	cases := []struct {
		name   string
		kinds  []activityv1.ActivityKind
		states []activityv1.ActivityState
		want   []uuid.UUID
	}{
		{"deployments", []activityv1.ActivityKind{kindDeployment}, nil, []uuid.UUID{f.deployment, f.degraded}},
		{
			"builds and runs", []activityv1.ActivityKind{kindBuild, kindJobRun}, nil,
			[]uuid.UUID{f.run, f.build, f.missed},
		},
		{"only failed", nil, []activityv1.ActivityState{stateFailed}, []uuid.UUID{f.build, f.degraded}},
		{"only succeeded", nil, []activityv1.ActivityState{stateSucceeded}, []uuid.UUID{f.run, f.deployment}},
		{"only other", nil, []activityv1.ActivityState{stateOther}, []uuid.UUID{f.missed}},
		{"only in progress", nil, []activityv1.ActivityState{stateProgress}, nil},
		{
			"failed runs", []activityv1.ActivityKind{kindJobRun}, []activityv1.ActivityState{stateFailed}, nil,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			resp := f.list(t, &activityv1.ListActivityRequest{
				Kinds: c.kinds, States: c.states, IncludeTotalCount: true,
			}, f.readers())
			if got := eventIDs(resp.GetEvents()); !slices.Equal(got, c.want) {
				t.Errorf("events = %v, want %v", got, c.want)
			}
			if resp.GetTotalCount() != int32(len(c.want)) {
				t.Errorf("total = %d, want %d", resp.GetTotalCount(), len(c.want))
			}
		})
	}
}

func TestListActivityPagesAcrossKinds(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	var got []uuid.UUID
	token := ""
	for range 10 {
		resp := f.list(t, &activityv1.ListActivityRequest{PageSize: 2, PageToken: token}, f.readers())
		got = append(got, eventIDs(resp.GetEvents())...)
		token = resp.GetNextPageToken()
		if token == "" {
			break
		}
	}
	want := []uuid.UUID{f.run, f.build, f.deployment, f.degraded, f.missed}
	if !slices.Equal(got, want) {
		t.Errorf("pages = %v, want %v", got, want)
	}
}

func TestListActivityPagesEventsOfOneInstantOneAtATime(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	at := bucketsBase.Add(150 * time.Minute)
	tied := []uuid.UUID{
		f.insertBuild(t, f.web, f.envID, "succeeded", at),
		f.insertRun(t, f.worker, f.envID, "failed", at),
	}
	slices.SortFunc(tied, func(a, b uuid.UUID) int { return -strings.Compare(a.String(), b.String()) })
	var got []uuid.UUID
	token := ""
	for range 10 {
		resp := f.list(t, &activityv1.ListActivityRequest{PageSize: 1, PageToken: token}, f.readers())
		got = append(got, eventIDs(resp.GetEvents())...)
		token = resp.GetNextPageToken()
		if token == "" {
			break
		}
	}
	want := []uuid.UUID{f.run, tied[0], tied[1], f.build, f.deployment, f.degraded, f.missed}
	if !slices.Equal(got, want) {
		t.Errorf("pages = %v, want %v", got, want)
	}
}

func TestListActivityKeepsResourcesTheCallerCanRead(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	workspace := f.list(t, &activityv1.ListActivityRequest{}, f.workspaceReaders())
	want := []uuid.UUID{f.run, f.build, f.hiddenDeployment, f.deployment, f.degraded, f.missed}
	if got := eventIDs(workspace.GetEvents()); !slices.Equal(got, want) {
		t.Errorf("workspace reader sees %v, want %v", got, want)
	}
	onlyWeb := []genDb.EntityScope{{EntityType: genDb.EntityTypeResource, EntityID: f.web, Scope: genDb.ScopeRead}}
	got := eventIDs(f.list(t, &activityv1.ListActivityRequest{}, onlyWeb).GetEvents())
	if !slices.Equal(got, []uuid.UUID{f.build}) {
		t.Errorf("a reader of one resource sees %v", got)
	}
	if got := f.list(t, &activityv1.ListActivityRequest{}, nil).GetEvents(); len(got) != 0 {
		t.Errorf("a caller without grants sees %v", eventIDs(got))
	}
	other := f.tenant.workspace(t, "other")
	req := &activityv1.ListActivityRequest{
		WorkspaceId:   other.String(),
		EnvironmentId: f.envID.String(),
		StartTime:     timestamppb.New(bucketsBase),
		EndTime:       timestamppb.New(bucketsBase.Add(activityWindowLength)),
	}
	scopes := []genDb.EntityScope{{EntityType: genDb.EntityTypeWorkspace, EntityID: other, Scope: genDb.ScopeRead}}
	ctx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{Scopes: scopes})
	resp, err := NewActivityServer(f.pool, f.queries).ListActivity(ctx, req)
	if err != nil || len(resp.GetEvents()) != 0 {
		t.Errorf("a reader of another workspace naming this environment sees %v, %v", eventIDs(resp.GetEvents()), err)
	}
}

func TestQueryActivityBucketsCountsKindsAndStates(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	req := &activityv1.QueryActivityBucketsRequest{
		WorkspaceId:   f.workspaceID.String(),
		EnvironmentId: f.envID.String(),
		StartTime:     timestamppb.New(bucketsBase),
		EndTime:       timestamppb.New(bucketsBase.Add(activityWindowLength)),
		BucketCount:   4,
	}
	if err := protovalidate.Validate(req); err != nil {
		t.Fatal(err)
	}
	ctx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{Scopes: f.readers()})
	resp, err := NewActivityServer(f.pool, f.queries).QueryActivityBuckets(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	count := func(kind activityv1.ActivityKind, state activityv1.ActivityState, n int32) *activityv1.ActivityCount {
		return &activityv1.ActivityCount{Kind: kind, State: state, Count: n}
	}
	// The hidden deployment is not readable.
	want := []*activityv1.ActivityBucket{
		{Index: 0, Counts: []*activityv1.ActivityCount{
			count(kindDeployment, stateFailed, 1), count(kindJobRun, stateOther, 1),
		}},
		{Index: 1, Counts: []*activityv1.ActivityCount{count(kindDeployment, stateSucceeded, 1)}},
		{Index: 2, Counts: []*activityv1.ActivityCount{count(kindBuild, stateFailed, 1)}},
		{Index: 3, Counts: []*activityv1.ActivityCount{count(kindJobRun, stateSucceeded, 1)}},
	}
	if !proto.Equal(&activityv1.QueryActivityBucketsResponse{Buckets: want}, resp) {
		t.Errorf("buckets = %v, want %v", resp.GetBuckets(), want)
	}

	req.Kinds = []activityv1.ActivityKind{kindDeployment}
	req.BucketCount = 1
	resp, err = NewActivityServer(f.pool, f.queries).QueryActivityBuckets(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	want = []*activityv1.ActivityBucket{{Index: 0, Counts: []*activityv1.ActivityCount{
		count(kindDeployment, stateSucceeded, 1), count(kindDeployment, stateFailed, 1),
	}}}
	if !proto.Equal(&activityv1.QueryActivityBucketsResponse{Buckets: want}, resp) {
		t.Errorf("deployment buckets = %v, want %v", resp.GetBuckets(), want)
	}
}

func TestEveryStoredStatusHasAnActivityState(t *testing.T) {
	t.Parallel()
	pool := dbtest.NewPool(t)
	for kind, enum := range map[string]string{
		activityDeployment: "deployment_status", activityBuild: "build_status", activityJobRun: "job_run_outcome",
	} {
		rows, err := pool.Query(t.Context(), "SELECT unnest(enum_range(NULL::"+enum+"))::text")
		if err != nil {
			t.Fatal(err)
		}
		statuses, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		for _, status := range statuses {
			if _, _, err := activityKindState(kind, status); err != nil {
				t.Error(err)
			}
		}
	}
}

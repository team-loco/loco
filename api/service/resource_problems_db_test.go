package service

import (
	"context"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const (
	problemsSilentRegion = "eu-de-1"
	problemsDown         = "down"
	problemsFailed       = "failed"
	problemsDegraded     = "degraded"
	problemsLost         = "lost"
	problemsPaused       = "paused"
	problemsRolling      = "rolling"
)

// problemsFixture adds to the resource list fixture, in prod:
//
//	Alpha    us-va-1 1/2 DEGRADED since +2h, us-ca-1 0/1 UNAVAILABLE since +1h
//	down     us-ca-1 0/1 UNAVAILABLE since +1h
//	degraded us-ca-1 1/1 degraded placement since +90m
//	failed   us-ca-1 1/1 failed placement since +3h
//	lost     eu-de-1 on a cluster silent since start: UNKNOWN
//	paused   us-ca-1 a paused job
//	rolling  us-ca-1 0/1 deploying
//
// svc stays HEALTHY, and staging's beta DEPLOYING.
type problemsFixture struct {
	*resourceListFixture
	start         time.Time
	silentCluster uuid.UUID
}

func newProblemsFixture(t *testing.T) *problemsFixture {
	t.Helper()
	f := &problemsFixture{
		resourceListFixture: newResourceListFixture(t),
		start:               time.Now().Add(-10 * time.Hour).UTC().Truncate(time.Second),
	}
	dbtest.SeedRegion(t, f.pool, problemsSilentRegion)
	if err := f.pool.QueryRow(context.Background(), `
INSERT INTO clusters (platforms, name, region, provider, is_active, is_default)
VALUES (ARRAY['linux/amd64'], 'c4', $1, 'kind', true, true) RETURNING id`, problemsSilentRegion).
		Scan(&f.silentCluster); err != nil {
		t.Fatalf("seed silent cluster: %v", err)
	}
	f.heartbeat(t, f.silentCluster, f.start, clusterHealthHealthy)
	for _, name := range []string{
		problemsDown, problemsFailed, problemsDegraded, problemsLost, problemsPaused, problemsRolling,
	} {
		f.ids[name] = f.tenant.resource(t, f.workspaceID, name, &resourcev1.ServiceSpec{})
	}
	f.deployResource(t, listAlpha, f.clusterID, f.envID, testRegion, 1)
	f.place(t, listAlpha, f.regionCluster, genDb.PlacementStatusRunning, 1, 2*time.Hour)
	f.place(t, listAlpha, f.clusterID, genDb.PlacementStatusRunning, 0, time.Hour)
	placed := []struct {
		name   string
		status genDb.PlacementStatus
		ready  int32
		since  time.Duration
	}{
		{problemsDown, genDb.PlacementStatusRunning, 0, time.Hour},
		{problemsDegraded, genDb.PlacementStatusDegraded, 1, 90 * time.Minute},
		{problemsFailed, genDb.PlacementStatusFailed, 1, 3 * time.Hour},
		{problemsPaused, genDb.PlacementStatusRunning, 0, time.Hour},
		{problemsRolling, genDb.PlacementStatusDeploying, 0, time.Hour},
	}
	for _, p := range placed {
		f.deployResource(t, p.name, f.clusterID, f.envID, testRegion, 1)
		f.place(t, p.name, f.clusterID, p.status, p.ready, p.since)
	}
	f.exec(t, "UPDATE resources SET type = 'job' WHERE id = $1", f.ids[problemsPaused])
	f.exec(t, `UPDATE resource_environments SET spec = spec || '{"paused": true}'
		WHERE resource_id = $1 AND environment_id = $2`, f.ids[problemsPaused], f.envID)
	f.deployResource(t, problemsLost, f.silentCluster, f.envID, problemsSilentRegion, 1)
	return f
}

// place sets name's prod placement on cluster to status with ready replicas, reported at start+since.
func (f *problemsFixture) place(
	t *testing.T,
	name string,
	cluster uuid.UUID,
	status genDb.PlacementStatus,
	ready int32,
	since time.Duration,
) {
	t.Helper()
	f.exec(t, `UPDATE placements SET status = $4, ready_replicas = $5, status_updated_at = $6,
		region_transition_to = '' WHERE resource_id = $1 AND environment_id = $2 AND cluster_id = $3`,
		f.ids[name], f.envID, cluster, status, ready, f.start.Add(since))
}

func (f *problemsFixture) problems(
	t *testing.T,
	ctx context.Context,
	pageSize int32,
	token string,
) *resourcev1.ListEnvironmentProblemsResponse {
	t.Helper()
	response, err := f.server().ListEnvironmentProblems(ctx, &resourcev1.ListEnvironmentProblemsRequest{
		WorkspaceId: f.workspaceID.String(), EnvironmentId: f.envID.String(), PageSize: pageSize, PageToken: token,
	})
	if err != nil {
		t.Fatalf("list problems: %v", err)
	}
	return response
}

// allProblems reads every page, pageSize problems at a time, as resource/region pairs.
func (f *problemsFixture) allProblems(t *testing.T, ctx context.Context, pageSize int32) []string {
	t.Helper()
	var got []string
	token := ""
	for {
		page := f.problems(t, ctx, pageSize, token)
		for _, problem := range page.GetProblems() {
			got = append(got, problem.GetName()+"/"+problem.GetRegion())
		}
		if token = page.GetNextPageToken(); token == "" {
			return got
		}
	}
}

func TestListEnvironmentProblemsOrdersWorstThenOldest(t *testing.T) {
	t.Parallel()
	f := newProblemsFixture(t)
	want := []string{
		listAlpha + "/" + testRegion,
		problemsDown + "/" + testRegion,
		problemsDegraded + "/" + testRegion,
		listAlpha + "/" + statusSecondRegion,
		problemsFailed + "/" + testRegion,
		problemsLost + "/" + problemsSilentRegion,
	}
	for _, pageSize := range []int32{0, 1, 2, 4} {
		if got := f.allProblems(t, f.ctx, pageSize); !slices.Equal(got, want) {
			t.Errorf("page size %d: problems = %v, want %v", pageSize, got, want)
		}
	}
	first := f.problems(t, f.ctx, 2, "")
	if first.GetResourceCount() != 5 || len(first.GetProblems()) != 2 || first.GetNextPageToken() == "" {
		t.Fatalf("first page = %v, want 2 of the problems of 5 resources and a next page", first)
	}
}

func TestListEnvironmentProblemsReportsWhatTheResourcePageShows(t *testing.T) {
	t.Parallel()
	f := newProblemsFixture(t)
	response := f.problems(t, f.ctx, 0, "")
	ids := make([]uuid.UUID, 0, len(response.GetProblems()))
	for _, problem := range response.GetProblems() {
		ids = append(ids, uuid.MustParse(problem.GetResourceId()))
	}
	statuses, err := f.server().environmentStatuses(f.ctx, ids)
	if err != nil {
		t.Fatalf("resource statuses: %v", err)
	}
	for _, problem := range response.GetProblems() {
		region := problemRegion(statuses[uuid.MustParse(problem.GetResourceId())], f.envID, problem.GetRegion())
		want := &resourcev1.ResourceProblem{
			ResourceId: problem.GetResourceId(), Name: problem.GetName(), Slug: problem.GetSlug(),
			Description: problem.GetDescription(), Region: region.GetRegion(), Status: region.GetStatus(),
			PlacementStatus: region.GetPlacementStatus(), Message: region.GetMessage(), Since: region.GetStatusSince(),
			Severity: region.GetProblemSeverity(),
		}
		if !proto.Equal(problem, want) ||
			region.GetProblemSeverity() != resourcev1.ProblemSeverity_PROBLEM_SEVERITY_ERROR {
			t.Errorf("problem %v, resource page shows %v", problem, region)
		}
	}
	healthy, err := f.server().environmentStatuses(f.ctx, []uuid.UUID{f.ids[listSvc]})
	if err != nil {
		t.Fatalf("healthy resource statuses: %v", err)
	}
	if region := problemRegion(healthy[f.ids[listSvc]], f.envID, testRegion); region == nil ||
		region.GetProblemSeverity() != resourcev1.ProblemSeverity_PROBLEM_SEVERITY_UNSPECIFIED {
		t.Errorf("healthy region = %v, want one without a problem", region)
	}
	lost := response.GetProblems()[len(response.GetProblems())-1]
	if lost.GetStatus() != resourcev1.ResourceStatus_RESOURCE_STATUS_UNKNOWN ||
		lost.GetMessage() != regionMessageClusterSilent || !lost.GetSince().AsTime().Equal(f.start) {
		t.Errorf("silent cluster's problem = %v, want UNKNOWN since its last heartbeat", lost)
	}
}

func problemRegion(
	environments []*resourcev1.EnvironmentStatus,
	environmentID uuid.UUID,
	region string,
) *resourcev1.RegionStatus {
	for _, environment := range environments {
		if environment.GetEnvironmentId() != environmentID.String() {
			continue
		}
		for _, candidate := range environment.GetRegions() {
			if candidate.GetRegion() == region {
				return candidate
			}
		}
	}
	return nil
}

func TestListEnvironmentProblemsShowsOnlyGrantedResources(t *testing.T) {
	t.Parallel()
	f := newProblemsFixture(t)
	ctx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{Scopes: []genDb.EntityScope{
		{EntityType: genDb.EntityTypeResource, EntityID: f.ids[listAlpha], Scope: genDb.ScopeRead},
		{EntityType: genDb.EntityTypeResource, EntityID: f.ids[listSvc], Scope: genDb.ScopeRead},
	}})
	want := []string{listAlpha + "/" + testRegion, listAlpha + "/" + statusSecondRegion}
	if got := f.allProblems(t, ctx, 1); !slices.Equal(got, want) {
		t.Errorf("granted problems = %v, want %v", got, want)
	}
	if count := f.problems(t, ctx, 0, "").GetResourceCount(); count != 1 {
		t.Errorf("granted resource count = %d, want 1", count)
	}
}

func TestListEnvironmentProblemsOfOneResource(t *testing.T) {
	t.Parallel()
	f := newProblemsFixture(t)
	granted := reqctx.WithPrincipal(context.Background(), reqctx.Principal{Scopes: []genDb.EntityScope{
		{EntityType: genDb.EntityTypeResource, EntityID: f.ids[listAlpha], Scope: genDb.ScopeRead},
	}})
	tests := []struct {
		name     string
		ctx      context.Context
		resource string
		want     []string
	}{
		{
			"two problem regions", f.ctx, listAlpha,
			[]string{listAlpha + "/" + testRegion, listAlpha + "/" + statusSecondRegion},
		},
		{"no problem", f.ctx, listSvc, nil},
		{"not granted", granted, problemsDown, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			token := ""
			for {
				page, err := f.server().ListEnvironmentProblems(tt.ctx, &resourcev1.ListEnvironmentProblemsRequest{
					WorkspaceId: f.workspaceID.String(), EnvironmentId: f.envID.String(), PageSize: 1,
					PageToken: token, ResourceId: f.ids[tt.resource].String(),
				})
				if err != nil {
					t.Fatalf("list problems: %v", err)
				}
				if want := int32(min(len(tt.want), 1)); page.GetResourceCount() != want {
					t.Errorf("resource count = %d, want %d", page.GetResourceCount(), want)
				}
				for _, problem := range page.GetProblems() {
					got = append(got, problem.GetName()+"/"+problem.GetRegion())
				}
				if token = page.GetNextPageToken(); token == "" {
					break
				}
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("problems = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestListEnvironmentProblemsRejectsAnotherWorkspacesEnvironment(t *testing.T) {
	t.Parallel()
	f := newProblemsFixture(t)
	other := f.tenant.defaultEnvironment(t, f.tenant.workspace(t, "other"))
	_, err := f.server().ListEnvironmentProblems(f.ctx, &resourcev1.ListEnvironmentProblemsRequest{
		WorkspaceId: f.workspaceID.String(), EnvironmentId: other.String(),
	})
	if codeOf(err) != connect.CodeNotFound {
		t.Errorf("another workspace's environment: %v, want NotFound", err)
	}
}

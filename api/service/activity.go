package service

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	genDb "github.com/team-loco/loco/api/gen/db"
	activityv1 "github.com/team-loco/loco/gen/go/loco/activity/v1"
)

// ActivityServer lists the deployments, builds and job runs of a workspace environment together.
type ActivityServer struct {
	db    *pgxpool.Pool
	authz *authz.Authorizer
}

func NewActivityServer(db *pgxpool.Pool, queries genDb.Querier) *ActivityServer {
	return &ActivityServer{db: db, authz: authz.New(queries)}
}

// Kind names as the activity queries spell them.
const (
	activityDeployment = "deployment"
	activityBuild      = "build"
	activityJobRun     = "job_run"
)

type activityKindName struct {
	kind activityv1.ActivityKind
	name string
}

// activityKinds names each kind, in the order the queries receive them.
var activityKinds = []activityKindName{
	{activityv1.ActivityKind_ACTIVITY_KIND_DEPLOYMENT, activityDeployment},
	{activityv1.ActivityKind_ACTIVITY_KIND_BUILD, activityBuild},
	{activityv1.ActivityKind_ACTIVITY_KIND_JOB_RUN, activityJobRun},
}

// activityStatuses lists the stored statuses each kind counts under each state.
var activityStatuses = map[string]map[activityv1.ActivityState][]string{
	activityDeployment: {
		activityv1.ActivityState_ACTIVITY_STATE_IN_PROGRESS: {
			string(genDb.DeploymentStatusBuilding), string(genDb.DeploymentStatusDeploying),
		},
		activityv1.ActivityState_ACTIVITY_STATE_SUCCEEDED: {string(genDb.DeploymentStatusRunning)},
		activityv1.ActivityState_ACTIVITY_STATE_FAILED: {
			string(genDb.DeploymentStatusFailed), string(genDb.DeploymentStatusDegraded),
		},
		activityv1.ActivityState_ACTIVITY_STATE_OTHER: {
			string(genDb.DeploymentStatusCanceled), string(genDb.DeploymentStatusSuperseded),
		},
	},
	activityBuild: {
		activityv1.ActivityState_ACTIVITY_STATE_IN_PROGRESS: {
			string(genDb.BuildStatusAwaitingUpload), string(genDb.BuildStatusQueued), string(genDb.BuildStatusRunning),
		},
		activityv1.ActivityState_ACTIVITY_STATE_SUCCEEDED: {string(genDb.BuildStatusSucceeded)},
		activityv1.ActivityState_ACTIVITY_STATE_FAILED:    {string(genDb.BuildStatusFailed)},
		activityv1.ActivityState_ACTIVITY_STATE_OTHER:     {string(genDb.BuildStatusCanceled)},
	},
	activityJobRun: {
		activityv1.ActivityState_ACTIVITY_STATE_IN_PROGRESS: {
			string(genDb.JobRunOutcomePending), string(genDb.JobRunOutcomeRunning),
		},
		activityv1.ActivityState_ACTIVITY_STATE_SUCCEEDED: {string(genDb.JobRunOutcomeSucceeded)},
		activityv1.ActivityState_ACTIVITY_STATE_FAILED: {
			string(genDb.JobRunOutcomeFailed), string(genDb.JobRunOutcomeTimedOut),
		},
		activityv1.ActivityState_ACTIVITY_STATE_OTHER: {
			string(genDb.JobRunOutcomeCanceled), string(genDb.JobRunOutcomeMissed),
		},
	},
}

// activityStates maps each kind's name to its stored statuses' states, the reverse of activityStatuses.
var activityStates = func() map[string]map[string]activityv1.ActivityState {
	states := map[string]map[string]activityv1.ActivityState{}
	for kind, byState := range activityStatuses {
		states[kind] = map[string]activityv1.ActivityState{}
		for state, statuses := range byState {
			for _, status := range statuses {
				states[kind][status] = state
			}
		}
	}
	return states
}()

// ListActivity lists the events of a workspace environment the caller can read, newest first.
func (s *ActivityServer) ListActivity(
	ctx context.Context,
	req *activityv1.ListActivityRequest,
) (*activityv1.ListActivityResponse, error) {
	scope, err := s.activityWindow(
		ctx, req.GetWorkspaceId(), req.GetEnvironmentId(), req.GetStartTime(), req.GetEndTime(), req.GetKinds(),
	)
	if err != nil {
		return nil, err
	}
	cursor, err := decodePositionCursor(req.GetPageToken())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidPageToken).WithCause(err)
	}
	var pageID *uuid.UUID
	if cursor.ID != nil {
		pageID = new(uuid.MustParse(*cursor.ID))
	}
	pageSize := normalizePageSize(req.GetPageSize())
	params := genDb.ListActivityParams{
		Kinds:              scope.kinds,
		WorkspaceID:        scope.workspaceID,
		EnvironmentID:      scope.environmentID,
		SystemRead:         scope.systemRead,
		OrganizationIds:    scope.readable.Organizations,
		WorkspaceIds:       scope.readable.Workspaces,
		ResourceIds:        scope.readable.Resources,
		Since:              scope.since,
		Until:              scope.until,
		DeploymentStatuses: statusesIn(activityDeployment, req.GetStates()),
		BuildStatuses:      statusesIn(activityBuild, req.GetStates()),
		RunOutcomes:        statusesIn(activityJobRun, req.GetStates()),
		PageAt:             cursor.CreatedAt,
		PageID:             pageID,
		PageSize:           pageSize + 1,
	}
	var events []*activityv1.ActivityEvent
	var token string
	err = readSnapshot(ctx, s.db, func(tx pgx.Tx) error {
		rows, readErr := genDb.New(plannedPerCall{tx}).ListActivity(ctx, params)
		if readErr != nil {
			return fmt.Errorf("list activity: %w", readErr)
		}
		rows, token = trimPage(rows, pageSize, func(row genDb.ListActivityRow) (uuid.UUID, time.Time) {
			return row.ID, row.At
		})
		events, readErr = activityEvents(ctx, genDb.New(tx), rows)
		return readErr
	})
	if err != nil {
		return nil, err
	}
	total, err := totalCount(ctx, req.GetIncludeTotalCount(), func(ctx context.Context, limit int32) (int64, error) {
		return genDb.New(plannedPerCall{s.db}).CountActivity(ctx, genDb.CountActivityParams{
			RowLimit: limit, Kinds: params.Kinds, WorkspaceID: params.WorkspaceID, EnvironmentID: params.EnvironmentID,
			SystemRead: params.SystemRead, OrganizationIds: params.OrganizationIds,
			WorkspaceIds: params.WorkspaceIds, ResourceIds: params.ResourceIds, Since: params.Since,
			Until: params.Until, DeploymentStatuses: params.DeploymentStatuses,
			BuildStatuses: params.BuildStatuses, RunOutcomes: params.RunOutcomes,
		})
	})
	if err != nil {
		return nil, fmt.Errorf("count activity: %w", err)
	}
	return &activityv1.ListActivityResponse{Events: events, NextPageToken: token, TotalCount: total}, nil
}

// QueryActivityBuckets counts the events of a workspace environment the caller can read, per equal
// time bucket of the window, kind and state.
func (s *ActivityServer) QueryActivityBuckets(
	ctx context.Context,
	req *activityv1.QueryActivityBucketsRequest,
) (*activityv1.QueryActivityBucketsResponse, error) {
	scope, err := s.activityWindow(
		ctx, req.GetWorkspaceId(), req.GetEnvironmentId(), req.GetStartTime(), req.GetEndTime(), req.GetKinds(),
	)
	if err != nil {
		return nil, err
	}
	rows, err := genDb.New(plannedPerCall{s.db}).QueryActivityBuckets(ctx, genDb.QueryActivityBucketsParams{
		Since:           scope.since,
		Until:           scope.until,
		BucketCount:     req.GetBucketCount(),
		Kinds:           scope.kinds,
		WorkspaceID:     scope.workspaceID,
		EnvironmentID:   scope.environmentID,
		SystemRead:      scope.systemRead,
		OrganizationIds: scope.readable.Organizations,
		WorkspaceIds:    scope.readable.Workspaces,
		ResourceIds:     scope.readable.Resources,
	})
	if err != nil {
		return nil, fmt.Errorf("query activity buckets: %w", err)
	}
	var buckets []*activityv1.ActivityBucket
	for _, row := range rows {
		kind, state, convErr := activityKindState(row.Kind, row.Status)
		if convErr != nil {
			return nil, convErr
		}
		if len(buckets) == 0 || buckets[len(buckets)-1].GetIndex() != row.Bucket {
			buckets = append(buckets, &activityv1.ActivityBucket{Index: row.Bucket})
		}
		last := buckets[len(buckets)-1]
		last.Counts = addCount(last.GetCounts(), kind, state, row.Count)
	}
	return &activityv1.QueryActivityBucketsResponse{Buckets: buckets}, nil
}

// addCount adds n events of kind in state to counts, which stay ordered by kind, then state.
func addCount(
	counts []*activityv1.ActivityCount,
	kind activityv1.ActivityKind,
	state activityv1.ActivityState,
	n int32,
) []*activityv1.ActivityCount {
	i, found := slices.BinarySearchFunc(counts, &activityv1.ActivityCount{Kind: kind, State: state},
		func(a, b *activityv1.ActivityCount) int {
			return cmp.Or(cmp.Compare(a.GetKind(), b.GetKind()), cmp.Compare(a.GetState(), b.GetState()))
		})
	if found {
		counts[i].Count = counts[i].GetCount() + n
		return counts
	}
	return slices.Insert(counts, i, &activityv1.ActivityCount{Kind: kind, State: state, Count: n})
}

// activityWindow is what both activity reads select by and what the caller may read.
type activityWindow struct {
	workspaceID, environmentID uuid.UUID
	since, until               time.Time
	kinds                      []string
	readable                   authz.ReadableEntities
	systemRead                 bool
}

func (s *ActivityServer) activityWindow(
	ctx context.Context,
	workspaceID, environmentID string,
	start, end *timestamppb.Timestamp,
	kinds []activityv1.ActivityKind,
) (activityWindow, error) {
	p, err := principalFrom(ctx)
	if err != nil {
		return activityWindow{}, err
	}
	if err = start.CheckValid(); err != nil {
		return activityWindow{}, connect.NewError(connect.CodeInvalidArgument, "invalid start_time").WithCause(err)
	}
	if err = end.CheckValid(); err != nil {
		return activityWindow{}, connect.NewError(connect.CodeInvalidArgument, "invalid end_time").WithCause(err)
	}
	scope := activityWindow{
		workspaceID:   uuid.MustParse(workspaceID),
		environmentID: uuid.MustParse(environmentID),
		since:         start.AsTime(),
		until:         end.AsTime(),
		readable:      s.authz.ReadableEntities(p.Scopes),
	}
	for _, k := range activityKinds {
		if len(kinds) == 0 || slices.Contains(kinds, k.kind) {
			scope.kinds = append(scope.kinds, k.name)
		}
	}
	scope.systemRead, err = systemReach(ctx, s.authz, p, actions.New(actions.ListResources, scope.workspaceID))
	if err != nil {
		return activityWindow{}, err
	}
	return scope, nil
}

// statusesIn returns the stored statuses of kind in states; empty for every status.
func statusesIn(kind string, states []activityv1.ActivityState) []string {
	var statuses []string
	for _, state := range states {
		statuses = append(statuses, activityStatuses[kind][state]...)
	}
	return statuses
}

func activityKindState(kind, status string) (activityv1.ActivityKind, activityv1.ActivityState, error) {
	i := slices.IndexFunc(activityKinds, func(k activityKindName) bool { return k.name == kind })
	state, ok := activityStates[kind][status]
	if i < 0 || !ok {
		return 0, 0, fmt.Errorf("no activity state for %s status %q", kind, status)
	}
	return activityKinds[i].kind, state, nil
}

// activityEvents reads the details of the listed events with q and returns them in the listed order.
func activityEvents(
	ctx context.Context,
	q *genDb.Queries,
	rows []genDb.ListActivityRow,
) ([]*activityv1.ActivityEvent, error) {
	ids := map[string][]uuid.UUID{}
	for _, row := range rows {
		ids[row.Kind] = append(ids[row.Kind], row.ID)
	}
	byID := make(map[uuid.UUID]*activityv1.ActivityEvent, len(rows))
	add := func(id uuid.UUID, kind, status string, at time.Time) (*activityv1.ActivityEvent, error) {
		_, state, err := activityKindState(kind, status)
		if err != nil {
			return nil, err
		}
		event := &activityv1.ActivityEvent{At: timestamppb.New(at), State: state}
		byID[id] = event
		return event, nil
	}

	if len(ids[activityDeployment]) > 0 {
		views, err := q.ListDeploymentViewsByID(ctx, ids[activityDeployment])
		if err != nil {
			return nil, fmt.Errorf("list activity deployments: %w", err)
		}
		rows := make([]genDb.GetDeploymentViewRow, len(views))
		for i, view := range views {
			rows[i] = genDb.GetDeploymentViewRow(view)
		}
		deployments, err := deploymentsToProto(ctx, q, rows)
		if err != nil {
			return nil, err
		}
		for i, deployment := range deployments {
			d := rows[i].Deployment
			event, err := add(d.ID, activityDeployment, string(d.Status), d.CreatedAt)
			if err != nil {
				return nil, err
			}
			listed(deployment, false)
			event.Detail = &activityv1.ActivityEvent_Deployment{Deployment: deployment}
		}
	}

	if len(ids[activityBuild]) > 0 {
		stored, err := q.ListBuildsByID(ctx, ids[activityBuild])
		if err != nil {
			return nil, fmt.Errorf("list activity builds: %w", err)
		}
		builds, err := buildsProto(ctx, q, stored)
		if err != nil {
			return nil, err
		}
		for i, build := range builds {
			event, err := add(stored[i].ID, activityBuild, string(stored[i].Status), stored[i].CreatedAt)
			if err != nil {
				return nil, err
			}
			event.Detail = &activityv1.ActivityEvent_Build{Build: build}
		}
	}

	if len(ids[activityJobRun]) > 0 {
		stored, err := q.ListJobRunsByID(ctx, ids[activityJobRun])
		if err != nil {
			return nil, fmt.Errorf("list activity job runs: %w", err)
		}
		runs, err := jobRunsProto(ctx, q, stored, false)
		if err != nil {
			return nil, err
		}
		for i, run := range runs {
			event, err := add(stored[i].ID, activityJobRun, string(stored[i].Outcome), stored[i].ScheduledAt)
			if err != nil {
				return nil, err
			}
			event.Detail = &activityv1.ActivityEvent_JobRun{JobRun: run}
		}
	}

	events := make([]*activityv1.ActivityEvent, len(rows))
	for i, row := range rows {
		event, ok := byID[row.ID]
		if !ok {
			return nil, fmt.Errorf("activity %s %s left the snapshot", row.Kind, row.ID)
		}
		events[i] = event
	}
	return events, nil
}

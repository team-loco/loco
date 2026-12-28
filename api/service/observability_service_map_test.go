package service

import (
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	genDb "github.com/team-loco/loco/api/gen/db"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	chClient "github.com/team-loco/loco/internal/clickhouse"
)

const (
	mapCallerSpan = "00000000000000c1"
	mapServerSpan = "00000000000000c2"
	mapServerKind = "Server"
	bothReader    = "both-reader"
)

// serviceMapSpan is one span of the trace every span of serviceMapFixture is in.
type serviceMapSpan struct {
	workspace, environment, resource uuid.UUID
	id, parent, kind, host           string
}

// serviceMapFixture stores web calling worker in production, worker calling web in staging, and web
// calling a span of another workspace that has the same trace and parent IDs as worker's.
type serviceMapFixture struct {
	*observabilityFixture
	client              observabilityClient
	production, staging uuid.UUID
	foreignEnvironment  uuid.UUID
	at                  time.Time
}

func newServiceMapFixture(t *testing.T) *serviceMapFixture {
	t.Helper()
	f := &serviceMapFixture{observabilityFixture: newObservabilityFixture(t), at: time.Now().UTC().Add(-time.Minute)}
	f.callers[bothReader] = []genDb.EntityScope{
		{EntityType: genDb.EntityTypeResource, EntityID: f.resource, Scope: genDb.ScopeRead},
		{EntityType: genDb.EntityTypeResource, EntityID: f.otherResource, Scope: genDb.ScopeRead},
	}
	f.production = f.tenant.defaultEnvironment(t, f.workspace)
	f.foreignEnvironment = f.tenant.defaultEnvironment(t, f.otherWorkspace)
	f.staging = f.tenant.environment(t, f.workspace, "staging")
	if _, err := f.queries.CopyEnvironmentResourceEnvironments(
		t.Context(),
		genDb.CopyEnvironmentResourceEnvironmentsParams{
			SourceEnvironmentID: f.production, TargetEnvironmentID: f.staging,
		},
	); err != nil {
		t.Fatal(err)
	}
	store := newTestClickHouse(t)
	f.client = f.observabilityFixture.client(t, store)
	f.insert(
		t,
		store,
		serviceMapSpan{f.workspace, f.production, f.resource, mapCallerSpan, "", "Client", applyWorker},
		serviceMapSpan{f.workspace, f.production, f.otherResource, mapServerSpan, mapCallerSpan, mapServerKind, ""},
		serviceMapSpan{f.workspace, f.staging, f.otherResource, mapCallerSpan, "", "Client", testPartial},
		serviceMapSpan{f.workspace, f.staging, f.resource, mapServerSpan, mapCallerSpan, mapServerKind, ""},
		serviceMapSpan{
			f.otherWorkspace,
			f.foreignEnvironment,
			f.foreignResource,
			mapServerSpan,
			mapCallerSpan,
			"Server",
			"",
		},
	)
	return f
}

func (f *serviceMapFixture) insert(t *testing.T, store *chClient.Client, spans ...serviceMapSpan) {
	t.Helper()
	batch, err := store.Conn().PrepareBatch(t.Context(), "INSERT INTO otel_traces "+
		"(Timestamp, TraceId, SpanId, ParentSpanId, SpanKind, SpanAttributes, ResourceAttributes)")
	if err != nil {
		t.Fatal(err)
	}
	for _, span := range spans {
		if err = batch.Append(f.at, observabilityTestTraceID, span.id, span.parent, span.kind,
			map[string]string{"server.address": span.host},
			map[string]string{
				workspaceAttribute: span.workspace.String(), environmentAttribute: span.environment.String(),
				resourceAttribute: span.resource.String(), retentionAttribute: "1",
			}); err != nil {
			t.Fatal(err)
		}
	}
	if err = batch.Send(); err != nil {
		t.Fatal(err)
	}
}

func (f *serviceMapFixture) request(
	workspace, environment uuid.UUID,
	resources ...uuid.UUID,
) *observabilityv1.QueryServiceMapRequest {
	scope := &observabilityv1.Scope{WorkspaceId: workspace.String(), EnvironmentId: environment.String()}
	for _, id := range resources {
		scope.ResourceIds = append(scope.ResourceIds, id.String())
	}
	return &observabilityv1.QueryServiceMapRequest{
		Scope: scope, StartTime: timestamppb.New(f.at.Add(-time.Hour)), EndTime: timestamppb.New(f.at.Add(time.Second)),
	}
}

// serviceMapLines is each line's caller and callee.
func serviceMapLines(response *observabilityv1.QueryServiceMapResponse) [][2]string {
	lines := make([][2]string, 0, len(response.GetLines()))
	for _, line := range response.GetLines() {
		lines = append(lines, [2]string{line.GetCallerResourceId(), line.GetCalleeResourceId()})
	}
	return lines
}

func TestServiceMapReturnsOnlyLinesTheCallerMayRead(t *testing.T) {
	t.Parallel()
	f := newServiceMapFixture(t)
	webToWorker := [][2]string{{f.resource.String(), f.otherResource.String()}}
	workerToWeb := [][2]string{{f.otherResource.String(), f.resource.String()}}
	for _, tc := range []struct {
		name, caller           string
		workspace, environment uuid.UUID
		resources              []uuid.UUID
		want                   [][2]string
		code                   connect.Code
	}{
		{"a workspace reader", workspaceReader, f.workspace, f.production, nil, webToWorker, 0},
		{"another environment of the same resources", workspaceReader, f.workspace, f.staging, nil, workerToWeb, 0},
		{
			"a workspace reader naming one end", workspaceReader, f.workspace, f.production,
			[]uuid.UUID{f.resource}, nil, 0,
		},
		{
			"a reader of one end naming it", resourceReader, f.workspace, f.production,
			[]uuid.UUID{f.resource}, nil, 0,
		},
		{
			"a reader of one end naming both", resourceReader, f.workspace, f.production,
			[]uuid.UUID{f.resource, f.otherResource}, nil, connect.CodePermissionDenied,
		},
		{
			"a reader of one end naming none", resourceReader, f.workspace, f.production,
			nil, nil, connect.CodePermissionDenied,
		},
		{
			"a reader of both ends naming both", bothReader, f.workspace, f.production,
			[]uuid.UUID{f.resource, f.otherResource}, webToWorker, 0,
		},
		{
			"another workspace's resource by name", orgReader, f.workspace, f.production,
			[]uuid.UUID{f.resource, f.foreignResource}, nil, 0,
		},
		{"another workspace's environment", workspaceReader, f.workspace, f.foreignEnvironment, nil, nil, 0},
		{
			"a workspace the caller cannot read", workspaceReader, f.otherWorkspace, f.foreignEnvironment,
			nil, nil, connect.CodePermissionDenied,
		},
		{"a stranger", stranger, f.workspace, f.production, nil, nil, connect.CodePermissionDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, err := f.client.QueryServiceMap(
				callerContext(t, tc.caller), f.request(tc.workspace, tc.environment, tc.resources...),
			)
			if tc.code != 0 {
				if connect.CodeOf(err) != tc.code {
					t.Fatalf("error = %v, want %v", err, tc.code)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := serviceMapLines(response); !slices.Equal(got, tc.want) {
				t.Errorf("lines = %v, want %v", got, tc.want)
			}
			if response.GetReadEndTime() == nil || response.GetTooMuchTraffic() {
				t.Errorf("response = %v, want the period read", response)
			}
		})
	}
}

func TestServiceMapLeavesOutADeletedResource(t *testing.T) {
	t.Parallel()
	f := newServiceMapFixture(t)
	ctx := callerContext(t, workspaceReader)
	if err := f.queries.DeleteResource(t.Context(), f.otherResource); err != nil {
		t.Fatal(err)
	}
	response, err := f.client.QueryServiceMap(ctx, f.request(f.workspace, f.production))
	if err != nil {
		t.Fatal(err)
	}
	if len(response.GetLines()) != 0 {
		t.Errorf("lines = %v, want none", response.GetLines())
	}
}

func TestServiceMapNeedsAnEnvironmentAndReadsNoFuture(t *testing.T) {
	t.Parallel()
	f := newServiceMapFixture(t)
	ctx := callerContext(t, workspaceReader)
	req := f.request(f.workspace, f.production)
	req.EndTime = timestamppb.New(time.Now().Add(time.Hour))
	response, err := f.client.QueryServiceMap(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.GetLines()) != 1 || response.GetReadEndTime().AsTime().After(time.Now()) {
		t.Errorf("response = %v, want one line read up to now", response)
	}
	req.Scope.EnvironmentId = ""
	if _, err = f.client.QueryServiceMap(ctx, req); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("without an environment: %v, want %v", err, connect.CodeInvalidArgument)
	}
}

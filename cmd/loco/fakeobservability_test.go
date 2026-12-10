package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/rogpeppe/go-internal/testscript"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/gen/go/loco/observability/v1/observabilityv1connect"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const fakeTraceAge = 10 * time.Second

// fakeTraces holds the traces the fake serves and what the CLI asked for.
type fakeTraces struct {
	summaries []*observabilityv1.TraceSummary
	spans     map[string][]*observabilityv1.TraceSpan
	scopes    []*observabilityv1.Scope
}

func cmdFakeObservability(ts *testscript.TestScript, api *fakeAPI, neg bool, args []string) bool {
	switch args[0] {
	case "trace":
		requireArgs(ts, neg, args, 3, "fakeapi trace <service> <root span>")
		api.mu.Lock()
		defer api.mu.Unlock()
		id, ok := api.platform.resourceID(args[1])
		if !ok {
			ts.Fatalf("fakeapi: no service %q", args[1])
		}
		api.platform.traces.add(id, args[2])
	case "tail-ends":
		requireArgs(ts, neg, args, 1, "fakeapi tail-ends")
		api.mu.Lock()
		api.platform.tailEnds = true
		api.mu.Unlock()
	case "telemetry-scope":
		requireArgs(ts, neg, args, 3, "fakeapi telemetry-scope <logs|traces> <environment>")
		checkTelemetryScope(ts, api, args[1], args[2])
	default:
		return false
	}
	return true
}

// add records a trace of resourceID that started fakeTraceAge ago, old enough for --follow to
// print: a root span with two children, the first stored twice with a child of its own and the
// second failed.
func (t *fakeTraces) add(resourceID, root string) {
	if t.spans == nil {
		t.spans = map[string][]*observabilityv1.TraceSpan{}
	}
	traceID := fmt.Sprintf("%032x", len(t.summaries)+1)
	start := time.Now().Add(-fakeTraceAge)
	t.summaries = append(t.summaries, &observabilityv1.TraceSummary{
		TraceId:       traceID,
		RootSpanName:  root,
		ResourceId:    resourceID,
		StartTime:     timestamppb.New(start),
		DurationNanos: uint64(120 * time.Millisecond),
		Status:        observabilityv1.TraceStatus_TRACE_STATUS_ERROR,
	})
	span := func(id, parent, name string, offset, duration time.Duration, status string) *observabilityv1.TraceSpan {
		return &observabilityv1.TraceSpan{
			TraceId:       traceID,
			SpanId:        id,
			ParentSpanId:  parent,
			Name:          name,
			ResourceId:    resourceID,
			StartTime:     timestamppb.New(start.Add(offset)),
			DurationNanos: uint64(duration),
			StatusCode:    status,
		}
	}
	t.spans[traceID] = []*observabilityv1.TraceSpan{
		span("0000000000000004", "0000000000000001", "charge card", 60*time.Millisecond, 50*time.Millisecond, "Error"),
		span("0000000000000003", "0000000000000002", "connect", 0, 2500*time.Microsecond, ""),
		span("0000000000000001", "", root, 0, 120*time.Millisecond, "Ok"),
		span("0000000000000002", "0000000000000001", "SELECT orders", 5*time.Millisecond, 30*time.Millisecond, "Ok"),
		span("0000000000000002", "0000000000000001", "SELECT orders", 5*time.Millisecond, 30*time.Millisecond, "Ok"),
	}
}

func checkTelemetryScope(ts *testscript.TestScript, api *fakeAPI, kind, env string) {
	api.mu.Lock()
	defer api.mu.Unlock()
	var scope *observabilityv1.Scope
	switch kind {
	case "logs":
		if queries := api.platform.logQueries; len(queries) > 0 {
			scope = queries[len(queries)-1].GetScope()
		}
	case "traces":
		if scopes := api.platform.traces.scopes; len(scopes) > 0 {
			scope = scopes[len(scopes)-1]
		}
	default:
		ts.Fatalf("fakeapi: unknown telemetry %q", kind)
	}
	if scope == nil {
		ts.Fatalf("fakeapi: no %s request", kind)
	}
	want, ok := api.platform.environmentID(env)
	if !ok {
		ts.Fatalf("fakeapi: no environment %q", env)
	}
	if scope.GetEnvironmentId() != want {
		ts.Fatalf("fakeapi: last %s scope environment = %q, want %q", kind, scope.GetEnvironmentId(), want)
	}
}

func (s *fakeProxyService) ListTraces(
	ctx context.Context,
	req *observabilityv1.ListTracesRequest,
) (*observabilityv1.ListTracesResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: observabilityv1connect.ObservabilityServiceListTracesProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	traces := &f.platform.traces
	traces.scopes = append(traces.scopes, req.GetScope())
	params := req.GetParams()
	ids := f.platform.scopeResourceIDs(req.GetScope())
	var matched []*observabilityv1.TraceSummary
	for _, summary := range traces.summaries {
		start := summary.GetStartTime().AsTime()
		if slices.Contains(ids, summary.GetResourceId()) &&
			strings.Contains(summary.GetRootSpanName(), params.GetQuery()) &&
			!start.Before(params.GetStartTime().AsTime()) && !start.After(params.GetEndTime().AsTime()) {
			matched = append(matched, summary)
		}
	}
	if params.GetOrderBy() == observabilityv1.TraceOrder_TRACE_ORDER_UNSPECIFIED || params.GetDescending() {
		slices.Reverse(matched)
	}
	offset := 0
	if token := params.GetPageToken(); token != "" {
		var err error
		if offset, err = strconv.Atoi(token); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, err.Error())
		}
	}
	end := len(matched)
	next := ""
	if size := int(params.GetPageSize()); size > 0 && offset+size < end {
		end = offset + size
		next = strconv.Itoa(end)
	}
	return &observabilityv1.ListTracesResponse{Summaries: matched[offset:end], NextPageToken: next}, nil
}

func (s *fakeProxyService) GetTrace(
	ctx context.Context,
	req *observabilityv1.GetTraceRequest,
) (*observabilityv1.GetTraceResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: observabilityv1connect.ObservabilityServiceGetTraceProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.platform.traces.scopes = append(f.platform.traces.scopes, req.GetScope())
	return &observabilityv1.GetTraceResponse{Spans: f.platform.traces.spans[req.GetParams().GetTraceId()]}, nil
}

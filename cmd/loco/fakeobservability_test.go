package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/rogpeppe/go-internal/testscript"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/gen/go/loco/observability/v1/observabilityv1connect"
	"github.com/team-loco/loco/internal/rpcerr"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var errFakeStreamDropped = errors.New("fakeapi: trace stream dropped")

const (
	fakeTraceAge = 10 * time.Second
	// fakeLateTraceAge is how long before it is stored a late trace started.
	fakeLateTraceAge = 2 * time.Minute
	// fakeTailPoll is how often the fake TailTraces looks for new traces.
	fakeTailPoll = 20 * time.Millisecond
)

// fakeMetrics is how a resource reports: whether it has 5xx responses, whether a second series
// stopped reporting ten minutes ago, and whether it runs in two regions. Like the API, a query that
// does not ask for regions separately reads a multi-region resource low: three quarters of the sum.
type fakeMetrics struct{ errors, stale, regions bool }

// fakeTraces holds the traces the fake serves and what the CLI asked for.
type fakeTraces struct {
	// metrics holds the resources that report metrics.
	metrics     map[string]fakeMetrics
	metricScope []*observabilityv1.Scope
	summaries   []*observabilityv1.TraceSummary
	spans       map[string][]*observabilityv1.TraceSpan
	// spanCount is how many spans GetTrace says a trace has when it returns only some, by trace ID.
	spanCount map[string]uint64
	scopes    []*observabilityv1.Scope
	// tailCursors holds the cursor of each TailTraces request.
	tailCursors []string
	// dropTail ends the open TailTraces stream with Unavailable after it sends what it has.
	dropTail bool
}

func cmdFakeObservability(ts *testscript.TestScript, api *fakeAPI, neg bool, args []string) bool {
	switch args[0] {
	case "trace", "late-trace":
		requireArgs(ts, neg, args, 3, "fakeapi "+args[0]+" <service> <root span>")
		api.mu.Lock()
		defer api.mu.Unlock()
		id, ok := api.platform.resourceID(args[1])
		if !ok {
			ts.Fatalf("fakeapi: no service %q", args[1])
		}
		age := fakeTraceAge
		if args[0] == "late-trace" {
			age = fakeLateTraceAge
		}
		api.platform.traces.add(id, args[2], age)
	case "truncate-trace":
		requireArgs(ts, neg, args, 3, "fakeapi truncate-trace <trace ID> <span count>")
		count, err := strconv.ParseUint(args[2], 10, 64)
		ts.Check(err)
		api.mu.Lock()
		defer api.mu.Unlock()
		api.platform.traces.spanCount = map[string]uint64{args[1]: count}
	case "drop-trace-tail":
		requireArgs(ts, neg, args, 1, "fakeapi drop-trace-tail")
		api.mu.Lock()
		defer api.mu.Unlock()
		api.platform.traces.dropTail = true
	case "trace-tail-cursors":
		requireArgs(ts, neg, args, 2, "fakeapi trace-tail-cursors <cursors>")
		api.mu.Lock()
		defer api.mu.Unlock()
		if got := fmt.Sprint(api.platform.traces.tailCursors); got != args[1] {
			ts.Fatalf("trace-tail-cursors = %s, want %s", got, args[1])
		}
	case "metrics":
		if neg || len(args) < 2 {
			ts.Fatalf("usage: fakeapi metrics <service> [errors] [stale] [regions] [stale]")
		}
		api.mu.Lock()
		defer api.mu.Unlock()
		id, ok := api.platform.resourceID(args[1])
		if !ok {
			ts.Fatalf("fakeapi: no service %q", args[1])
		}
		if api.platform.traces.metrics == nil {
			api.platform.traces.metrics = map[string]fakeMetrics{}
		}
		api.platform.traces.metrics[id] = fakeMetrics{
			errors:  slices.Contains(args[2:], "errors"),
			stale:   slices.Contains(args[2:], "stale"),
			regions: slices.Contains(args[2:], "regions"),
		}
	case "tail-ends":
		requireArgs(ts, neg, args, 1, "fakeapi tail-ends")
		api.mu.Lock()
		api.platform.tailEnds = true
		api.mu.Unlock()
	case "telemetry-scope":
		requireArgs(ts, neg, args, 3, "fakeapi telemetry-scope <logs|traces|metrics> <environment>")
		checkTelemetryScope(ts, api, args[1], args[2])
	default:
		return false
	}
	return true
}

// add stores a trace of resourceID that started age ago: a root span with two children, the first
// with a child of its own and the second failed.
func (t *fakeTraces) add(resourceID, root string, age time.Duration) {
	if t.spans == nil {
		t.spans = map[string][]*observabilityv1.TraceSpan{}
	}
	traceID := fmt.Sprintf("%032x", len(t.summaries)+1)
	start := time.Now().Add(-age)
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
	case "metrics":
		if scopes := api.platform.traces.metricScope; len(scopes) > 0 {
			scope = scopes[len(scopes)-1]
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

// TailTraces sends the scope's traces in the order they were stored, from the request's cursor, or
// from its start time.
func (s *fakeProxyService) TailTraces(
	ctx context.Context,
	req *observabilityv1.TailTracesRequest,
	stream observabilityv1connect.ObservabilityServiceTailTracesServerStream,
) error {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: observabilityv1connect.ObservabilityServiceTailTracesProcedure},
		info.RequestHeader(),
	); err != nil {
		return err
	}
	position := 0
	if req.GetCursor() != "" {
		var err error
		if position, err = strconv.Atoi(req.GetCursor()); err != nil {
			return connect.NewError(connect.CodeInvalidArgument, err.Error())
		}
	}
	f.mu.Lock()
	traces := &f.platform.traces
	traces.tailCursors = append(traces.tailCursors, req.GetCursor())
	traces.scopes = append(traces.scopes, req.GetScope())
	ids := f.platform.scopeResourceIDs(req.GetScope())
	f.mu.Unlock()
	for {
		f.mu.Lock()
		var matched []*observabilityv1.TraceSummary
		for _, summary := range traces.summaries[position:] {
			if slices.Contains(ids, summary.GetResourceId()) &&
				strings.Contains(summary.GetRootSpanName(), req.GetQuery()) &&
				!summary.GetStartTime().AsTime().Before(req.GetStartTime().AsTime()) {
				matched = append(matched, summary)
			}
		}
		position = len(traces.summaries)
		drop := traces.dropTail
		traces.dropTail = false
		f.mu.Unlock()
		if len(matched) > 0 {
			response := &observabilityv1.TailTracesResponse{Summaries: matched, Cursor: strconv.Itoa(position)}
			if err := stream.Send(response); err != nil {
				return err
			}
		}
		if drop {
			return rpcerr.New(connect.CodeUnavailable, errFakeStreamDropped)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(fakeTailPoll):
		}
	}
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
	id := req.GetParams().GetTraceId()
	spans := f.platform.traces.spans[id]
	response := &observabilityv1.GetTraceResponse{Spans: spans, SpanCount: uint64(len(spans))}
	if count, truncated := f.platform.traces.spanCount[id]; truncated {
		response.SpansTruncated, response.SpanCount = true, count
	}
	return response, nil
}

// fakeMetricValues are the newest readings of a resource that reports metrics; an older reading of
// each is half as large.
var fakeMetricValues = map[string]float64{
	"k8s.pod.cpu.usage":             0.25,
	"k8s.pod.memory.working_set":    256 << 20,
	"cluster.upstream_rq_completed": 12.5,
	"cluster.upstream_rq_xx":        0.5,
}

func (s *fakeProxyService) QueryMetrics(
	ctx context.Context,
	req *observabilityv1.QueryMetricsRequest,
) (*observabilityv1.QueryMetricsResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: observabilityv1connect.ObservabilityServiceQueryMetricsProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	traces := &f.platform.traces
	traces.metricScope = append(traces.metricScope, req.GetScope())
	params := req.GetParams()
	value, ok := fakeMetricValues[params.GetMetricName()]
	if !ok {
		return nil, connect.NewError(connect.CodeInvalidArgument, "unknown metric "+params.GetMetricName())
	}
	var series []*observabilityv1.MetricSeries
	for _, id := range f.platform.scopeResourceIDs(req.GetScope()) {
		reporting, reports := traces.metrics[id]
		if !reports || (params.GetMetricName() == "cluster.upstream_rq_xx" && !reporting.errors) {
			continue
		}
		end := params.GetEndTime().AsTime()
		point := func(v float64) []*observabilityv1.MetricPoint {
			return []*observabilityv1.MetricPoint{
				{Timestamp: timestamppb.New(end.Add(-2 * time.Minute)), Value: v / 2},
				{Timestamp: timestamppb.New(end.Add(-time.Minute)), Value: v},
			}
		}
		switch {
		case reporting.regions && req.GetParams().GetByRegion():
			for _, region := range []string{"us-west", "eu-west"} {
				series = append(series, &observabilityv1.MetricSeries{
					ResourceId: id,
					Labels:     map[string]string{"loco.region": region},
					Points:     point(value),
				})
			}
		case reporting.regions:
			series = append(series, &observabilityv1.MetricSeries{ResourceId: id, Points: point(value * 1.5)})
		default:
			series = append(series, &observabilityv1.MetricSeries{ResourceId: id, Points: point(value)})
		}
		if reporting.stale {
			old := &observabilityv1.MetricPoint{Timestamp: timestamppb.New(end.Add(-10 * time.Minute)), Value: 1000}
			series = append(series, &observabilityv1.MetricSeries{
				ResourceId: id,
				Points:     []*observabilityv1.MetricPoint{old},
			})
		}
	}
	return &observabilityv1.QueryMetricsResponse{Series: series}, nil
}

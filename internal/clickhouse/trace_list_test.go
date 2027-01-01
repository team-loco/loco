package clickhouse

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
)

// listSpan is a stored span of the trace list fixture.
type listSpan struct {
	trace, id, parent, name, service, status string
	workspace, environment, resource         string
	at                                       time.Time
	duration                                 time.Duration
	attributes                               map[string]string
	component                                string
	httpStatus                               uint32
}

const (
	listTraces = 12
	listWindow = 6 * time.Second
	listUserID = "user.id"

	statusError = "Error"
)

// insertListSpans stores the same trace IDs in three scopes with other values, some crossing the range's edges.
func insertListSpans(t *testing.T, f *queryFixture, start time.Time) []listSpan {
	t.Helper()
	var spans []listSpan
	for scope, tenant := range [][2]string{
		{testWorkspaceID, testEnvironmentID},
		{testWorkspaceID, testOtherEnvironmentID},
		{testOtherWorkspaceID, testEnvironmentID},
	} {
		for trace := range listTraces {
			if (trace+scope)%6 == 5 {
				continue
			}
			for i := range trace%4 + 1 + scope {
				resource := []string{testResourceID, testWorkerResourceID}[(trace+i)%2]
				span := listSpan{
					trace: fmt.Sprintf("%032x", trace+1), id: fmt.Sprintf("span-%d", i), parent: "span-0",
					name: fmt.Sprintf("GET /%d", (trace+i)%5), service: "resource-" + resource,
					workspace: tenant[0], environment: tenant[1], resource: resource,
					at:         start.Add(time.Duration(trace%5)*time.Second + time.Duration(i)*200*time.Millisecond),
					duration:   time.Duration(trace%3+scope+1) * 300 * time.Millisecond,
					attributes: map[string]string{listUserID: strconv.Itoa((trace + i) % 7)},
				}
				if i == 0 && trace != 3 {
					span.parent = ""
				}
				if trace == 9 && i == 1 {
					// A second root that starts before the first.
					span.parent, span.at = "", span.at.Add(-300*time.Millisecond)
				}
				if trace%5 == 2 {
					span.service = "own-name"
				}
				if trace%4 == 1 && i == 1 {
					span.status, span.component = statusError, "loco-gateway"
				}
				if trace%4 != 0 {
					span.httpStatus = uint32(100*(trace%4) + 200)
					span.attributes[summaryHTTPStatus] = strconv.Itoa(int(span.httpStatus))
				}
				if trace%3 == 0 {
					span.attributes[httpRouteAttribute] = fmt.Sprintf("/route/%d", i)
				}
				if trace%3 != 1 {
					span.attributes[urlPathAttribute] = fmt.Sprintf("/path/%d", i)
				}
				if trace == 10 && i == 0 {
					span.at = start.Add(-time.Second)
				}
				if trace == 7 && i == 2 {
					span.at = start.Add(listWindow + time.Second)
				}
				spans = append(spans, span)
				if trace == 6 && i == 1 {
					spans = append(spans, span)
				}
			}
		}
	}
	batch, err := f.conn.PrepareBatch(t.Context(), "INSERT INTO otel_traces (Timestamp, TraceId, SpanId, "+
		"ParentSpanId, SpanName, ServiceName, Duration, StatusCode, ResourceAttributes, SpanAttributes)")
	if err != nil {
		t.Fatal(err)
	}
	for _, span := range spans {
		resource := tenantAttributes(span.workspace, span.environment, span.resource)
		if span.component != "" {
			resource[platformComponentAttribute] = span.component
		}
		if err := batch.Append(span.at, span.trace, span.id, span.parent, span.name, span.service,
			uint64(span.duration), span.status, resource, span.attributes); err != nil {
			t.Fatal(err)
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}
	return spans
}

// listedTrace is a trace's expected summary and its spans in the scope and range, the root first.
type listedTrace struct {
	summary *observabilityv1.TraceSummary
	spans   []listSpan
}

func expectedTraces(spans []listSpan, scope *observabilityv1.Scope, start time.Time) []listedTrace {
	byTrace := make(map[string][]listSpan)
	for _, span := range spans {
		inScope := span.workspace == scope.GetWorkspaceId() &&
			(scope.GetEnvironmentId() == "" || span.environment == scope.GetEnvironmentId()) &&
			(len(scope.GetResourceIds()) == 0 || slices.Contains(scope.GetResourceIds(), span.resource))
		if inScope && !span.at.Before(start) && !span.at.After(start.Add(listWindow)) {
			byTrace[span.trace] = append(byTrace[span.trace], span)
		}
	}
	traces := make([]listedTrace, 0, len(byTrace))
	for id, spans := range byTrace {
		slices.SortFunc(spans, func(a, b listSpan) int {
			return cmp.Or(min(len(a.parent), 1)-min(len(b.parent), 1), a.at.Compare(b.at), cmp.Compare(a.id, b.id))
		})
		root := spans[0]
		summary := &observabilityv1.TraceSummary{
			TraceId: id, RootSpanName: root.name, ServiceName: root.service, ResourceId: root.resource,
			HttpStatusCode: root.httpStatus,
			Status:         observabilityv1.TraceStatus_TRACE_STATUS_OK,
		}
		for _, key := range []string{urlPathAttribute, httpRouteAttribute} {
			if path := root.attributes[key]; path != "" {
				summary.HttpPath, summary.HttpPathSource = path, key
			}
		}
		first, last, ids := root.at, root.at, make(map[string]bool)
		for _, span := range spans {
			if span.at.Before(first) {
				first = span.at
			}
			if end := span.at.Add(span.duration); end.After(last) {
				last = end
			}
			if span.status != "" {
				summary.Status = observabilityv1.TraceStatus_TRACE_STATUS_ERROR
			}
			if span.component != "" {
				summary.PlatformComponents = []string{span.component}
			}
			ids[span.id] = true
		}
		summary.StartTime, summary.DurationNanos = timestamppb.New(first), uint64(last.Sub(first))
		summary.SpanCount = uint64(len(ids))
		traces = append(traces, listedTrace{summary, spans})
	}
	return traces
}

// checkTraceList reads req in pages of size and compares every summary with want, in order.
func checkTraceList(
	t *testing.T,
	f *queryFixture,
	req *observabilityv1.ListTracesRequest,
	filter TraceFilter,
	size int32,
	want []listedTrace,
) {
	t.Helper()
	req = proto.CloneOf(req)
	for read := 0; ; {
		page := queryTraceSummaries(t, f, req, filter, size)
		if page.GetTotalCount() != uint64(len(want)) {
			t.Fatalf("total %d, want %d", page.GetTotalCount(), len(want))
		}
		if rows := min(int(size), len(want)-read); len(page.GetSummaries()) != rows {
			t.Fatalf("%d summaries after %d, want %d", len(page.GetSummaries()), read, rows)
		}
		for _, summary := range page.GetSummaries() {
			if !proto.Equal(summary, want[read].summary) {
				t.Fatalf("summary %d:\n got %v\nwant %v", read, summary, want[read].summary)
			}
			read++
		}
		if more := read < len(want); more != (page.GetNextPageToken() != "") {
			t.Fatalf("next page token %q after %d of %d", page.GetNextPageToken(), read, len(want))
		}
		if req.Params.PageToken = page.GetNextPageToken(); req.GetParams().GetPageToken() == "" {
			return
		}
	}
}

func listScopes() map[string]*observabilityv1.Scope {
	return map[string]*observabilityv1.Scope{
		"one workspace":    {WorkspaceId: testWorkspaceID},
		"second workspace": {WorkspaceId: testOtherWorkspaceID},
		"one environment":  {WorkspaceId: testWorkspaceID, EnvironmentId: testOtherEnvironmentID},
		"one resource": {
			WorkspaceId: testWorkspaceID, EnvironmentId: testEnvironmentID, ResourceIds: []string{testWorkerResourceID},
		},
	}
}

func listRequest(scope *observabilityv1.Scope, start time.Time) *observabilityv1.ListTracesRequest {
	return &observabilityv1.ListTracesRequest{
		Scope: scope,
		Params: &observabilityv1.ListTracesParams{
			StartTime: timestamppb.New(start), EndTime: timestamppb.New(start.Add(listWindow)), IncludeTotalCount: true,
		},
	}
}

func TestListTracesOrdersEveryPage(t *testing.T) {
	f := newQueryFixture(t)
	start := f.start.Add(time.Minute)
	spans := insertListSpans(t, f, start)
	// The names order the resources in reverse of their IDs.
	resources := []ResourceName{{ID: testResourceID, Name: "zebra"}, {ID: testWorkerResourceID, Name: "ant"}}
	names := make(map[string]string)
	for _, resource := range resources {
		names["resource-"+resource.ID] = resource.Name
	}
	for order, compare := range map[observabilityv1.TraceOrder]func(a, b *observabilityv1.TraceSummary) int{
		observabilityv1.TraceOrder_TRACE_ORDER_START_TIME: func(a, b *observabilityv1.TraceSummary) int {
			return a.GetStartTime().AsTime().Compare(b.GetStartTime().AsTime())
		},
		observabilityv1.TraceOrder_TRACE_ORDER_DURATION: func(a, b *observabilityv1.TraceSummary) int {
			return cmp.Compare(a.GetDurationNanos(), b.GetDurationNanos())
		},
		observabilityv1.TraceOrder_TRACE_ORDER_OPERATION: func(a, b *observabilityv1.TraceSummary) int {
			return cmp.Compare(a.GetRootSpanName(), b.GetRootSpanName())
		},
		observabilityv1.TraceOrder_TRACE_ORDER_RESOURCE: func(a, b *observabilityv1.TraceSummary) int {
			return cmp.Compare(cmp.Or(names[a.GetServiceName()], a.GetServiceName()),
				cmp.Or(names[b.GetServiceName()], b.GetServiceName()))
		},
		observabilityv1.TraceOrder_TRACE_ORDER_STATUS: func(a, b *observabilityv1.TraceSummary) int {
			return cmp.Compare(a.GetHttpStatusCode(), b.GetHttpStatusCode())
		},
		observabilityv1.TraceOrder_TRACE_ORDER_SPAN_COUNT: func(a, b *observabilityv1.TraceSummary) int {
			return cmp.Compare(a.GetSpanCount(), b.GetSpanCount())
		},
	} {
		for name, scope := range listScopes() {
			want := expectedTraces(spans, scope, start)
			for _, sign := range []int{1, -1} {
				t.Run(fmt.Sprintf("%s/%s/%d", order, name, sign), func(t *testing.T) {
					slices.SortFunc(want, func(a, b listedTrace) int {
						return cmp.Or(sign*compare(a.summary, b.summary),
							cmp.Compare(a.summary.GetTraceId(), b.summary.GetTraceId()))
					})
					req := listRequest(scope, start)
					req.Params.OrderBy, req.Params.Descending = order, sign < 0
					checkTraceList(t, f, req, TraceFilter{Resources: resources}, 3, want)
				})
			}
		}
	}
}

func TestListTracesFiltersEveryPage(t *testing.T) {
	f := newQueryFixture(t)
	start := f.start.Add(time.Minute)
	spans := insertListSpans(t, f, start)
	anySpan := func(match func(listSpan) bool) func(listedTrace) bool {
		return func(trace listedTrace) bool { return slices.ContainsFunc(trace.spans, match) }
	}
	failed := func(trace listedTrace) bool {
		return trace.summary.GetStatus() == observabilityv1.TraceStatus_TRACE_STATUS_ERROR
	}
	matches := map[string]func(listedTrace) bool{
		"status:error": failed,
		"status:ok":    func(trace listedTrace) bool { return !failed(trace) },
		"duration:>=700": func(trace listedTrace) bool {
			return trace.summary.GetDurationNanos() >= uint64(700*time.Millisecond)
		},
		"spans:2..3": func(trace listedTrace) bool {
			return trace.summary.GetSpanCount() >= 2 && trace.summary.GetSpanCount() <= 3
		},
		`span:"GET /2"`:                          anySpan(func(span listSpan) bool { return span.name == "GET /2" }),
		"trace:0000000000000000000000000000000*": func(listedTrace) bool { return true },
		"trace:" + fmt.Sprintf("%032x", 3): func(trace listedTrace) bool {
			return trace.summary.GetTraceId() == fmt.Sprintf("%032x", 3)
		},
		"resource:worker": anySpan(func(span listSpan) bool { return span.resource == testWorkerResourceID }),
		"user.id:4":       anySpan(func(span listSpan) bool { return span.attributes[listUserID] == "4" }),
		`"get /1"`:        func(trace listedTrace) bool { return trace.summary.GetRootSpanName() == "GET /1" },
		"user.id:4 -status:error": func(trace listedTrace) bool {
			return !failed(trace) && slices.ContainsFunc(trace.spans, func(span listSpan) bool {
				return span.attributes[listUserID] == "4"
			})
		},
	}
	for _, query := range slices.Sorted(maps.Keys(matches)) {
		for name, scope := range listScopes() {
			t.Run(strings.ReplaceAll(query, "/", "_")+"/"+name, func(t *testing.T) {
				want := slices.DeleteFunc(expectedTraces(spans, scope, start), func(trace listedTrace) bool {
					return !matches[query](trace)
				})
				slices.SortFunc(want, func(a, b listedTrace) int {
					return cmp.Or(b.summary.GetStartTime().AsTime().Compare(a.summary.GetStartTime().AsTime()),
						cmp.Compare(a.summary.GetTraceId(), b.summary.GetTraceId()))
				})
				checkTraceList(t, f, listRequest(scope, start), traceFilter(t, query), 3, want)
			})
		}
	}
}

func TestSummarizeTracesLeavesOutADeletedTrace(t *testing.T) {
	f := newQueryFixture(t)
	start := f.start.Add(time.Minute)
	insertListSpans(t, f, start)
	req := listRequest(&observabilityv1.Scope{WorkspaceId: testWorkspaceID}, start)
	picked, _, err := f.client.pickTraces(t.Context(), req, TraceFilter{}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.conn.Exec(t.Context(), "DELETE FROM otel_traces WHERE TraceId = ?", picked[1].id); err != nil {
		t.Fatal(err)
	}
	summaries, err := f.client.summarizeTraces(t.Context(), req, picked)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(summaries))
	for _, summary := range summaries {
		got = append(got, summary.GetTraceId())
	}
	if want := []string{picked[0].id, picked[2].id, picked[3].id}; !slices.Equal(got, want) {
		t.Errorf("summaries = %v, want %v", got, want)
	}
}

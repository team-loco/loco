package clickhouse

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
)

const (
	knownTraceID = "0123456789abcdef0123456789abcdef"
	otherTraceID = "fedcba9876543210fedcba9876543210"
)

func TestGetTraceReturnsAllScopedSpans(t *testing.T) {
	f, list := newTraceSummaryFixture(t)
	// A trace can outlive the list window and the configured list page size.
	batch, prepareErr := f.conn.PrepareBatch(
		t.Context(),
		"INSERT INTO otel_traces (Timestamp, TraceId, SpanId, ResourceAttributes)",
	)
	if prepareErr != nil {
		t.Fatal(prepareErr)
	}
	for i := range 5 {
		if err := batch.Append(
			f.start.Add(time.Duration(i)*time.Hour),
			fmt.Sprintf("%032x", 1),
			fmt.Sprintf("late-%d", i),
			tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID),
		); err != nil {
			t.Fatal(err)
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, workspace, environment string
		resources                    []string
		count                        int
		errors                       uint64
		duration                     time.Duration
	}{
		{"workspace", testWorkspaceID, testEnvironmentID, nil, 7, 1, 4 * time.Hour},
		{"resource", testWorkspaceID, testEnvironmentID, []string{testWorkerResourceID}, 1, 1, 3 * time.Second},
		{"separate workspace", testOtherWorkspaceID, testEnvironmentID, nil, 1, 0, time.Hour},
		{"other environment", testWorkspaceID, testOtherEnvironmentID, nil, 1, 0, time.Hour},
		{"unknown workspace", testUnknownWorkspaceID, testEnvironmentID, nil, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := &observabilityv1.GetTraceRequest{
				Params: &observabilityv1.GetTraceParams{
					TraceId: fmt.Sprintf("%032x", 1),
				},
				Scope: &observabilityv1.Scope{
					WorkspaceId:   tc.workspace,
					EnvironmentId: tc.environment,
					ResourceIds:   tc.resources,
				},
			}
			response, err := f.client.GetTrace(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			if len(response.GetSpans()) != tc.count || response.GetSpanCount() != uint64(tc.count) ||
				response.GetSpansTruncated() {
				t.Fatalf("want all %d spans: %v", tc.count, response)
			}
			if response.GetErrorCount() != tc.errors || response.GetDurationNanos() != uint64(tc.duration) {
				t.Errorf("%d errors in %d ns, want %d in %v",
					response.GetErrorCount(), response.GetDurationNanos(), tc.errors, tc.duration)
			}
			for _, span := range response.GetSpans() {
				if span.GetWorkspaceId() != tc.workspace || span.GetEnvironmentId() != tc.environment ||
					span.GetTraceId() != req.GetParams().GetTraceId() {
					t.Fatalf("scope: %v", span)
				}
				if len(tc.resources) > 0 && !slices.Contains(tc.resources, span.GetResourceId()) {
					t.Fatalf("resource: %v", span)
				}
			}
		})
	}
	list.Params.PageSize = 1
	summaries, err := f.client.ListTraces(t.Context(), list, TraceFilter{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries.GetSummaries()) != 1 {
		t.Fatalf("list page: %v", summaries)
	}
}
func TestTraceSpansCarryEventsAndLinks(t *testing.T) {
	f := newQueryFixture(t)
	timestamp := f.start.Add(time.Minute + time.Nanosecond)
	exceptionTime := timestamp.Add(time.Millisecond + time.Nanosecond)
	link := map[string]string{"messaging.operation": "process"}
	exception := map[string]string{
		"exception.type":       "ValueError",
		"exception.message":    "bad input",
		"exception.stacktrace": "Traceback (most recent call last):\n  File \"app.py\", line 1",
	}
	batch, err := f.conn.PrepareBatch(
		t.Context(),
		"INSERT INTO otel_traces (Timestamp, TraceId, SpanId, ResourceAttributes, "+
			"Events.Timestamp, Events.Name, Events.Attributes, Links.TraceId, Links.SpanId, Links.TraceState, Links.Attributes)",
	)
	if err != nil {
		t.Fatal(err)
	}
	attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID)
	if err = batch.Append(
		timestamp, knownTraceID, "1111111111111111", attrs,
		[]time.Time{timestamp, exceptionTime},
		[]string{"retry", "exception"},
		[]map[string]string{{}, exception},
		[]string{knownTraceID, otherTraceID},
		[]string{"2222222222222222", "3333333333333333"},
		[]string{"", "vendor=state"},
		[]map[string]string{{}, link},
	); err != nil {
		t.Fatal(err)
	}
	if err = batch.Send(); err != nil {
		t.Fatal(err)
	}
	response, err := f.client.GetTrace(
		t.Context(),
		&observabilityv1.GetTraceRequest{
			Params: &observabilityv1.GetTraceParams{
				TraceId: knownTraceID,
			},
			Scope: &observabilityv1.Scope{WorkspaceId: testWorkspaceID},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.GetSpans()) != 1 {
		t.Fatalf("spans = %v, want one", response.GetSpans())
	}
	events := response.GetSpans()[0].GetEvents()
	if len(events) != 2 ||
		events[0].GetName() != "retry" || !events[0].GetTimestamp().AsTime().Equal(timestamp) ||
		len(events[0].GetAttributes()) != 0 ||
		events[1].GetName() != "exception" || !events[1].GetTimestamp().AsTime().Equal(exceptionTime) ||
		!maps.Equal(events[1].GetAttributes(), exception) {
		t.Errorf("events = %v", events)
	}
	links := response.GetSpans()[0].GetLinks()
	if len(links) != 2 ||
		links[0].GetTraceId() != knownTraceID || links[0].GetSpanId() != "2222222222222222" ||
		len(links[0].GetAttributes()) != 0 ||
		links[1].GetTraceId() != otherTraceID || links[1].GetSpanId() != "3333333333333333" ||
		!maps.Equal(links[1].GetAttributes(), link) {
		t.Errorf("links = %v", links)
	}
}

func TestGetTraceLookupRetainsRecentSpansOfLongTraces(t *testing.T) {
	f := newQueryFixture(t)
	batch, prepareErr := f.conn.PrepareBatch(
		t.Context(),
		"INSERT INTO otel_traces (Timestamp, TraceId, SpanId, ResourceAttributes)",
	)
	if prepareErr != nil {
		t.Fatal(prepareErr)
	}
	attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID)
	for _, span := range []struct {
		id        string
		timestamp time.Time
	}{
		{"expired-root", f.start.Add(-(testRetentionDays*24 + 1) * time.Hour)},
		{"recent-child", f.start},
	} {
		if err := batch.Append(span.timestamp, knownTraceID, span.id, attrs); err != nil {
			t.Fatal(err)
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}
	if err := f.conn.Exec(
		t.Context(),
		"ALTER TABLE otel_traces_trace_id_ts MATERIALIZE TTL SETTINGS mutations_sync = 2",
	); err != nil {
		t.Fatal(err)
	}
	response, err := f.client.GetTrace(t.Context(), &observabilityv1.GetTraceRequest{
		Params: &observabilityv1.GetTraceParams{
			TraceId: knownTraceID,
		},
		Scope: &observabilityv1.Scope{WorkspaceId: testWorkspaceID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(
		response.GetSpans(),
		func(span *observabilityv1.TraceSpan) bool { return span.GetSpanId() == "recent-child" },
	) {
		t.Fatalf("lookup expired before its recent span: %v", response)
	}
}

const (
	linkingStatus  = "Error"
	linkingService = "loco-controller"
)

type linkedSpan struct {
	at                     time.Duration
	trace, span            string
	workspace, environment string
	linkTrace, linkSpan    []string
}

func insertLinkedSpans(t *testing.T, f *queryFixture, resource string, spans []linkedSpan) {
	t.Helper()
	batch, err := f.conn.PrepareBatch(
		t.Context(),
		"INSERT INTO otel_traces (Timestamp, TraceId, SpanId, SpanName, ServiceName, Duration, StatusCode, "+
			"ResourceAttributes, Links.TraceId, Links.SpanId, Links.TraceState, Links.Attributes)",
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, span := range spans {
		if err := batch.Append(
			f.start.Add(span.at), span.trace, span.span, "placement.reconcile", linkingService,
			uint64(time.Millisecond), linkingStatus,
			tenantAttributes(span.workspace, span.environment, resource),
			span.linkTrace, span.linkSpan,
			make([]string, len(span.linkTrace)), make([]map[string]string, len(span.linkTrace)),
		); err != nil {
			t.Fatal(err)
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}
}

func TestGetTraceReturnsSpansLinkingToIt(t *testing.T) {
	f := newQueryFixture(t)
	const rootSpan, childSpan, linkingSpan = "aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb", "cccccccccccccccc"
	const otherEnvironmentSpan = "eeeeeeeeeeeeeeee"
	ws, env := testWorkspaceID, testEnvironmentID
	toRoot := []string{rootSpan}
	insertLinkedSpans(t, f, testResourceID, []linkedSpan{
		{30 * time.Second, fmt.Sprintf("%032x", 2), "ffffffffffffffff", ws, env, []string{knownTraceID}, toRoot},
		{time.Minute, knownTraceID, rootSpan, ws, env, nil, nil},
		{time.Minute, knownTraceID, childSpan, ws, env, []string{knownTraceID}, toRoot},
		{
			2 * time.Minute, otherTraceID, linkingSpan, ws, env,
			[]string{fmt.Sprintf("%032x", 1), knownTraceID, knownTraceID}, []string{rootSpan, childSpan, childSpan},
		},
		{2 * time.Minute, otherTraceID, "dddddddddddddddd", testOtherWorkspaceID, env, []string{knownTraceID}, toRoot},
		{
			3 * time.Minute, otherTraceID, otherEnvironmentSpan, ws, testOtherEnvironmentID,
			[]string{knownTraceID}, toRoot,
		},
	})
	get := func(environment string) *observabilityv1.GetTraceResponse {
		t.Helper()
		response, err := f.client.GetTrace(t.Context(), &observabilityv1.GetTraceRequest{
			Params: &observabilityv1.GetTraceParams{
				TraceId: knownTraceID,
			},
			Scope: &observabilityv1.Scope{WorkspaceId: ws, EnvironmentId: environment},
		})
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	spanIDs := func(response *observabilityv1.GetTraceResponse) []string {
		ids := make([]string, 0, len(response.GetLinkedFrom()))
		for _, linking := range response.GetLinkedFrom() {
			ids = append(ids, linking.GetSpanId())
		}
		return ids
	}
	// The workspace scope sees the other environment's span; the span before the trace started is never read.
	if ids := spanIDs(get("")); !slices.Equal(ids, []string{linkingSpan, otherEnvironmentSpan}) {
		t.Errorf("workspace linked from = %v", ids)
	}
	response := get(env)
	if len(response.GetLinkedFrom()) != 1 || response.GetLinkedFromTruncated() {
		t.Fatalf("linked from = %v, truncated %v; want only the other trace's span in the environment",
			response.GetLinkedFrom(), response.GetLinkedFromTruncated())
	}
	linking := response.GetLinkedFrom()[0]
	if linking.GetTargetSpanId() != childSpan || linking.GetTraceId() != otherTraceID ||
		linking.GetSpanId() != linkingSpan || linking.GetName() != "placement.reconcile" ||
		linking.GetServiceName() != linkingService || linking.GetDurationNanos() != uint64(time.Millisecond) ||
		linking.GetStatusCode() != linkingStatus || !linking.GetStartTime().AsTime().Equal(f.start.Add(2*time.Minute)) {
		t.Errorf("linked from = %v", linking)
	}

	many := make([]linkedSpan, linkedFromLimit)
	for i := range many {
		many[i] = linkedSpan{
			3*time.Minute + time.Duration(i)*time.Second, fmt.Sprintf("%032x", i+2), fmt.Sprintf("%016x", i),
			ws, env, []string{knownTraceID}, toRoot,
		}
	}
	insertLinkedSpans(t, f, testResourceID, many)
	response = get(env)
	linkedFrom := response.GetLinkedFrom()
	if len(linkedFrom) != linkedFromLimit || !response.GetLinkedFromTruncated() ||
		linkedFrom[0].GetSpanId() != linkingSpan ||
		linkedFrom[linkedFromLimit-1].GetSpanId() != fmt.Sprintf("%016x", linkedFromLimit-2) {
		t.Errorf("capped linked from: %d spans, truncated %v", len(linkedFrom), response.GetLinkedFromTruncated())
	}
}

func TestGetTraceReturnsSpansItLinksTo(t *testing.T) {
	f := newQueryFixture(t)
	const rootSpan, childSpan = "aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb"
	const earlierSpan, laterSpan, workerSpan = "1111111111111111", "2222222222222222", "3333333333333333"
	const foreignSpan, unstoredSpan = "4444444444444444", "5555555555555555"
	ws, env := testWorkspaceID, testEnvironmentID
	otherWorkspaceTrace, workerTrace := fmt.Sprintf("%032x", 3), fmt.Sprintf("%032x", 4)
	unstoredTrace := fmt.Sprintf("%032x", 5)
	// The root span links twice to one target and once to each of the others, after a full cap of
	// links that lack a trace or span ID.
	linkTraces := make([]string, 0, linkedToLimit+7)
	linkSpans := make([]string, 0, linkedToLimit+7)
	for i := range linkedToLimit {
		if i%2 == 0 {
			linkTraces, linkSpans = append(linkTraces, ""), append(linkSpans, fmt.Sprintf("%016x", i))
		} else {
			linkTraces, linkSpans = append(linkTraces, fmt.Sprintf("%032x", i+linkedToLimit)), append(linkSpans, "")
		}
	}
	linkTraces = append(linkTraces,
		otherTraceID, knownTraceID, otherWorkspaceTrace, workerTrace, unstoredTrace, otherTraceID, otherTraceID,
	)
	linkSpans = append(linkSpans, earlierSpan, childSpan, foreignSpan, workerSpan, unstoredSpan, laterSpan, earlierSpan)
	insertLinkedSpans(t, f, testResourceID, []linkedSpan{
		{30 * time.Second, otherTraceID, earlierSpan, ws, env, nil, nil},
		{time.Minute, knownTraceID, rootSpan, ws, env, linkTraces, linkSpans},
		{time.Minute, knownTraceID, childSpan, ws, env, nil, nil},
		{2 * time.Minute, otherTraceID, laterSpan, ws, env, nil, nil},
		{2 * time.Minute, otherWorkspaceTrace, foreignSpan, testOtherWorkspaceID, env, nil, nil},
	})
	insertLinkedSpans(t, f, testWorkerResourceID, []linkedSpan{
		{3 * time.Minute, workerTrace, workerSpan, ws, env, nil, nil},
	})
	get := func(resources ...string) *observabilityv1.GetTraceResponse {
		t.Helper()
		response, err := f.client.GetTrace(t.Context(), &observabilityv1.GetTraceRequest{
			Params: &observabilityv1.GetTraceParams{TraceId: knownTraceID},
			Scope:  &observabilityv1.Scope{WorkspaceId: ws, ResourceIds: resources},
		})
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	targets := func(response *observabilityv1.GetTraceResponse) []string {
		ids := make([]string, 0, len(response.GetLinkedTo()))
		for _, target := range response.GetLinkedTo() {
			ids = append(ids, target.GetTraceId()+"/"+target.GetSpanId())
		}
		return ids
	}
	// A target in this trace is in spans; the other workspace's and the unstored targets are absent.
	response := get()
	if ids := targets(response); response.GetLinkedToTruncated() || !slices.Equal(ids, []string{
		otherTraceID + "/" + earlierSpan, otherTraceID + "/" + laterSpan, workerTrace + "/" + workerSpan,
	}) {
		t.Fatalf("workspace linked to = %v, truncated %v", ids, response.GetLinkedToTruncated())
	}
	want := &observabilityv1.TraceLinkTarget{
		TraceId:       otherTraceID,
		SpanId:        earlierSpan,
		Name:          "placement.reconcile",
		ServiceName:   linkingService,
		StartTime:     timestamppb.New(f.start.Add(30 * time.Second)),
		DurationNanos: uint64(time.Millisecond),
		StatusCode:    linkingStatus,
	}
	if target := response.GetLinkedTo()[0]; !proto.Equal(target, want) {
		t.Errorf("linked to = %v, want %v", target, want)
	}
	if ids := targets(get(testResourceID)); !slices.Equal(ids, []string{
		otherTraceID + "/" + earlierSpan, otherTraceID + "/" + laterSpan,
	}) {
		t.Errorf("resource linked to = %v, want the other resource's target absent", ids)
	}
}

func TestGetTraceCapsTheSpansItLinksTo(t *testing.T) {
	f := newQueryFixture(t)
	ws, env := testWorkspaceID, testEnvironmentID
	// A same-trace link does not count toward the cap.
	linkTraces := append(make([]string, 0, linkedToLimit+2), knownTraceID)
	linkSpans := append(make([]string, 0, linkedToLimit+2), "aaaaaaaaaaaaaaaa")
	spans := make([]linkedSpan, 0, linkedToLimit+2)
	for i := range linkedToLimit + 1 {
		trace, span := fmt.Sprintf("%032x", i+1), fmt.Sprintf("%016x", i+1)
		linkTraces, linkSpans = append(linkTraces, trace), append(linkSpans, span)
		spans = append(spans, linkedSpan{time.Duration(i) * time.Second, trace, span, ws, env, nil, nil})
	}
	insertLinkedSpans(t, f, testResourceID, append(spans, linkedSpan{
		10 * time.Minute, knownTraceID, "aaaaaaaaaaaaaaaa", ws, env, linkTraces, linkSpans,
	}))
	response, err := f.client.GetTrace(t.Context(), &observabilityv1.GetTraceRequest{
		Params: &observabilityv1.GetTraceParams{TraceId: knownTraceID},
		Scope:  &observabilityv1.Scope{WorkspaceId: ws},
	})
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, linkedToLimit)
	for _, target := range response.GetLinkedTo() {
		ids = append(ids, target.GetSpanId())
	}
	// The first link is the same-trace one; the next linkedToLimit are looked up.
	if !response.GetLinkedToTruncated() || !slices.Equal(ids, linkSpans[1:linkedToLimit+1]) {
		t.Errorf("capped linked to: %v, truncated %v", ids, response.GetLinkedToTruncated())
	}
}

// insertSpans stores the spans rows selects as (Offset in ms, Span, Parent, Attributes) in knownTraceID, each
// 100 ms long and with an error status when its Attributes have an error key.
func insertSpans(t *testing.T, f *queryFixture, rows string) {
	t.Helper()
	if err := f.conn.Exec(
		t.Context(),
		"INSERT INTO otel_traces (Timestamp, TraceId, SpanId, ParentSpanId, ResourceAttributes, SpanAttributes, "+
			"Duration, StatusCode) "+
			"SELECT ? + toIntervalMillisecond(Offset), ?, toString(Span), Parent, ?, Attributes, 100000000, "+
			"if(mapContains(Attributes, 'error'), 'Error', 'Unset') FROM ("+rows+")",
		f.start, knownTraceID, tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID),
	); err != nil {
		t.Fatal(err)
	}
}

func getKnownTrace(t *testing.T, f *queryFixture) *observabilityv1.GetTraceResponse {
	t.Helper()
	return getKnownTraceWithin(t, f, 0)
}

// getKnownTraceWithin fails the test when one of the trace's queries needs more than memory bytes; 0 is no limit.
func getKnownTraceWithin(t *testing.T, f *queryFixture, memory int) *observabilityv1.GetTraceResponse {
	t.Helper()
	ctx := clickhouse.Context(t.Context(), clickhouse.WithSettings(clickhouse.Settings{"max_memory_usage": memory}))
	response, err := f.client.GetTrace(ctx, &observabilityv1.GetTraceRequest{
		Params: &observabilityv1.GetTraceParams{TraceId: knownTraceID},
		Scope:  &observabilityv1.Scope{WorkspaceId: testWorkspaceID},
	})
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func keptSpans(response *observabilityv1.GetTraceResponse) map[string]*observabilityv1.TraceSpan {
	kept := make(map[string]*observabilityv1.TraceSpan, len(response.GetSpans()))
	for _, span := range response.GetSpans() {
		kept[span.GetSpanId()] = span
	}
	return kept
}

func TestGetTraceKeepsTheRootAndTheEarliestSpans(t *testing.T) {
	f := newQueryFixture(t)
	// The root's clock runs a minute late, so every other span is stored as starting before it.
	insertSpans(t, f, `
		SELECT 60000 AS Offset, 'root' AS Span, '' AS Parent, map() AS Attributes
		UNION ALL SELECT number, concat('call-', toString(number)), 'root',
			if(number >= 5990, map('error', 'yes'), map()) FROM numbers(6000)`)
	response := getKnownTrace(t, f)
	kept := keptSpans(response)
	if !response.GetSpansTruncated() || response.GetSpanCount() != 6001 || len(kept) != maxTraceSpans {
		t.Fatalf("kept %d of %d spans, truncated %v; want %d of 6001",
			len(kept), response.GetSpanCount(), response.GetSpansTruncated(), maxTraceSpans)
	}
	// The first call starts at 0 and the root, a minute later, ends last; the failed calls are all left out.
	if response.GetErrorCount() != 10 || response.GetDurationNanos() != uint64(60100*time.Millisecond) {
		t.Errorf("%d errors in %d ns, want 10 in the whole trace's 60.1 s",
			response.GetErrorCount(), response.GetDurationNanos())
	}
	for id, want := range map[string]bool{"root": true, "call-0": true, "call-4998": true, "call-4999": false} {
		if got := kept[id] != nil; got != want {
			t.Errorf("span %s kept = %v, want %v", id, got, want)
		}
	}
}

func TestGetTraceBoundsTheResponseSize(t *testing.T) {
	f := newQueryFixture(t)
	insertSpans(t, f, `SELECT number AS Offset, number AS Span, if(number = 0, '', '0') AS Parent,
		mapConcat(map('prompt', repeat('x', 200000)), if(number >= 30, map('error', 'yes'), map())) AS Attributes
		FROM numbers(40)`)
	response := getKnownTrace(t, f)
	kept := keptSpans(response)
	if size := proto.Size(response); size > maxSpansBytes+1024 {
		t.Errorf("response is %d bytes, over the spans' %d", size, maxSpansBytes)
	}
	// 15 spans of 200 kB and their other fields fit in 3 MiB.
	if !response.GetSpansTruncated() || response.GetSpanCount() != 40 || len(kept) != 15 || kept["14"] == nil {
		t.Errorf("kept %d of %d spans, truncated %v; want the first 15 of 40",
			len(kept), response.GetSpanCount(), response.GetSpansTruncated())
	}
	// The failed spans and the one that ends last, 39 ms after the first, are all left out.
	if response.GetErrorCount() != 10 || response.GetDurationNanos() != uint64(139*time.Millisecond) {
		t.Errorf("%d errors in %d ns, want 10 in the whole trace's 139 ms",
			response.GetErrorCount(), response.GetDurationNanos())
	}
}

func TestGetTraceOmitsTheDetailsOfAHugeSpan(t *testing.T) {
	f := newQueryFixture(t)
	insertSpans(t, f, `
		SELECT 0 AS Offset, 'root' AS Span, '' AS Parent, map('body', repeat('xxxx', 1000000)) AS Attributes
		UNION ALL SELECT 1, 'child', 'root', map('body', 'short')`)
	response := getKnownTrace(t, f)
	kept := keptSpans(response)
	if len(kept) != 2 || response.GetSpansTruncated() {
		t.Fatalf("kept %d spans, truncated %v; want both", len(kept), response.GetSpansTruncated())
	}
	if root := kept["root"]; !root.GetDetailsOmitted() || len(root.GetSpanAttributes()) != 0 {
		t.Errorf("root has %d attributes, details omitted %v", len(root.GetSpanAttributes()), root.GetDetailsOmitted())
	}
	if child := kept["child"]; child.GetDetailsOmitted() || child.GetSpanAttributes()["body"] != "short" {
		t.Errorf("child = %v, want its attributes", child)
	}
}

func TestGetTraceCountsASpanStoredTwiceOnce(t *testing.T) {
	f := newQueryFixture(t)
	insertSpans(t, f, `SELECT number % 3000 AS Offset, number % 3000 AS Span, if(Span = 0, '', '0') AS Parent,
		map('error', 'yes') AS Attributes FROM numbers(6000)`)
	response := getKnownTrace(t, f)
	if len(response.GetSpans()) != 3000 || response.GetSpanCount() != 3000 || response.GetErrorCount() != 3000 ||
		response.GetSpansTruncated() {
		t.Errorf("%d of %d spans, %d errors, truncated %v; want all 3000",
			len(response.GetSpans()), response.GetSpanCount(), response.GetErrorCount(), response.GetSpansTruncated())
	}
}

// insertWideSpans stores 150 root spans, each with 500 kB in column and the ID the SQL expression span gives.
func insertWideSpans(t *testing.T, f *queryFixture, span, column string) {
	t.Helper()
	// A merged part has one ServiceName dictionary, which a read loads whole.
	if err := f.conn.Exec(t.Context(), "SYSTEM STOP MERGES otel_traces"); err != nil {
		t.Fatal(err)
	}
	if err := f.conn.Exec(t.Context(), "INSERT INTO otel_traces (Timestamp, TraceId, SpanId, ResourceAttributes, "+
		column+") SELECT ? + toIntervalMillisecond(number), ?, "+span+", ?, "+
		"concat(toString(number), repeat('x', 500000)) FROM numbers(150) "+
		"SETTINGS max_block_size = 8, min_insert_block_size_bytes = 8000000",
		f.start, knownTraceID, tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID),
	); err != nil {
		t.Fatal(err)
	}
}

const wideTraceMemory = 64 << 20

func TestGetTraceReadsOneCopyOfAWideSpan(t *testing.T) {
	f := newQueryFixture(t)
	insertWideSpans(t, f, "'wide'", "StatusMessage")
	response := getKnownTraceWithin(t, f, wideTraceMemory)
	if len(response.GetSpans()) != 1 || response.GetSpanCount() != 1 || response.GetSpansTruncated() {
		t.Errorf("%d of %d spans, truncated %v; want the one span",
			len(response.GetSpans()), response.GetSpanCount(), response.GetSpansTruncated())
	}
}

func TestGetTraceBoundsWhatItReadsByEveryField(t *testing.T) {
	for _, column := range []string{"ScopeName", "ScopeVersion", "ServiceName"} {
		t.Run(column, func(t *testing.T) {
			f := newQueryFixture(t)
			insertWideSpans(t, f, "toString(number)", column)
			response := getKnownTraceWithin(t, f, wideTraceMemory)
			if len(response.GetSpans()) != 6 || response.GetSpanCount() != 150 || !response.GetSpansTruncated() {
				t.Errorf("%d of %d spans, truncated %v; want the first 6 of 150",
					len(response.GetSpans()), response.GetSpanCount(), response.GetSpansTruncated())
			}
		})
	}
}

func TestGetTraceOrdersASpanByTheCopyItReturns(t *testing.T) {
	f := newQueryFixture(t)
	// "moved" is stored as a child at 0 and a root at 20, and each span counts for 1 MiB of the 6 MiB read.
	insertSpans(t, f, `
		SELECT 0 AS Offset, 'moved' AS Span, 'root-1' AS Parent, map('body', repeat('xx', 550000)) AS Attributes
		UNION ALL SELECT 20, 'moved', '', map('body', repeat('xx', 550000))
		UNION ALL SELECT number, concat('root-', toString(number)), '', map('body', repeat('xx', 550000))
			FROM numbers(1, 6)`)
	response := getKnownTrace(t, f)
	ids := make([]string, 0, len(response.GetSpans()))
	for _, span := range response.GetSpans() {
		ids = append(ids, span.GetSpanId())
	}
	if want := []string{"root-1", "root-2", "root-3", "root-4", "root-5", "root-6"}; !slices.Equal(ids, want) {
		t.Errorf("spans = %v, want %v", ids, want)
	}
	if response.GetSpanCount() != 7 || !response.GetSpansTruncated() {
		t.Errorf("%d spans, truncated %v; want 7, truncated", response.GetSpanCount(), response.GetSpansTruncated())
	}
}

func TestTraceSpanCount(t *testing.T) {
	small := &observabilityv1.TraceSpan{}
	large := &observabilityv1.TraceSpan{StatusMessage: strings.Repeat("x", 1_000_000)}
	for _, tc := range []struct {
		name      string
		span      *observabilityv1.TraceSpan
		rows      int
		bytes     uint64
		total     uint64
		kept      int
		truncated bool
		count     uint64
	}{
		{"no spans", small, 0, 100, 0, 0, false, 0},
		{"total ahead of a complete list", small, 5, 100, 6, 5, false, 5},
		{"total behind a complete list", small, 5, 100, 4, 5, false, 5},
		{"exactly the most spans", small, maxTraceSpans, 100, maxTraceSpans, maxTraceSpans, false, maxTraceSpans},
		{"cut by count", small, maxTraceSpans + 1, 100, 9000, maxTraceSpans, true, 9000},
		{"cut by count, total behind", small, maxTraceSpans + 1, 100, 10, maxTraceSpans, true, maxTraceSpans + 1},
		{"exactly the most bytes", small, 6, maxSpanBytes, 6, 6, false, 6},
		{"cut by bytes", small, 7, maxSpanBytes, 150, 6, true, 150},
		{"a span counts for at most maxSpanBytes", small, 6, 100 * maxSpanBytes, 6, 6, false, 6},
		{"cut by the response limit", large, 5, 100, 5, 3, true, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spans := slices.Repeat([]*observabilityv1.TraceSpan{tc.span}, tc.rows)
			kept := keptSpanCount(spans, slices.Repeat([]uint64{tc.bytes}, tc.rows))
			truncated := kept < tc.rows
			count := spanCount(kept, truncated, tc.total)
			if kept != tc.kept || truncated != tc.truncated || count != tc.count {
				t.Errorf("kept %d of %d, truncated %v; want %d of %d, truncated %v",
					kept, count, truncated, tc.kept, tc.count, tc.truncated)
			}
		})
	}
}

func TestSpanBytesCoversEveryColumnOfASpan(t *testing.T) {
	f := newQueryFixture(t)
	var expression string
	if err := f.conn.QueryRow(t.Context(), "SELECT default_expression FROM system.columns "+
		"WHERE database = currentDatabase() AND table = 'otel_traces' AND name = 'SpanBytes'").Scan(&expression); err != nil {
		t.Fatal(err)
	}
	expression = strings.TrimSuffix(strings.TrimPrefix(strings.ReplaceAll(expression, "`", ""), "byteSize("), ")")
	measured := strings.Split(expression, ", ")
	for column := range strings.SplitSeq(spanColumns, ", ") {
		if !slices.Contains(measured, column) {
			t.Errorf("SpanBytes leaves out %s", column)
		}
	}
}

func TestGetTraceReturnsALinkedSpanOnce(t *testing.T) {
	f := newQueryFixture(t)
	ws, env := testWorkspaceID, testEnvironmentID
	insertLinkedSpans(t, f, testResourceID, []linkedSpan{
		{time.Minute, knownTraceID, summaryRootSpan, ws, env, []string{otherTraceID}, []string{"target"}},
	})
	if err := f.conn.Exec(t.Context(), "INSERT INTO otel_traces (Timestamp, TraceId, SpanId, Duration, "+
		"ResourceAttributes) SELECT ? + toIntervalSecond(number), ?, 'target', number, ? FROM numbers(101)",
		f.start, otherTraceID, tenantAttributes(ws, env, testResourceID)); err != nil {
		t.Fatal(err)
	}
	response := getKnownTrace(t, f)
	if len(response.GetLinkedTo()) != 1 || response.GetLinkedToTruncated() {
		t.Fatalf("linked to %d spans, truncated %v; want one",
			len(response.GetLinkedTo()), response.GetLinkedToTruncated())
	}
	if start := response.GetLinkedTo()[0].GetStartTime().AsTime(); !start.Equal(f.start) {
		t.Errorf("linked span starts at %v, want its earliest copy's %v", start, f.start)
	}
}

func TestGetTraceReturnsALinkingSpanOnce(t *testing.T) {
	f := newQueryFixture(t)
	ws, env := testWorkspaceID, testEnvironmentID
	insertLinkedSpans(t, f, testResourceID, []linkedSpan{{0, knownTraceID, summaryRootSpan, ws, env, nil, nil}})
	if err := f.conn.Exec(t.Context(), "INSERT INTO otel_traces (Timestamp, TraceId, SpanId, Duration, "+
		"ResourceAttributes, Links.TraceId, Links.SpanId, Links.TraceState, Links.Attributes) "+
		"SELECT ? + toIntervalSecond(number), ?, 'linking', number, ?, [?], ['root'], [''], [map()] FROM numbers(101)",
		f.start, otherTraceID, tenantAttributes(ws, env, testResourceID), knownTraceID); err != nil {
		t.Fatal(err)
	}
	response := getKnownTrace(t, f)
	if len(response.GetLinkedFrom()) != 1 || response.GetLinkedFromTruncated() {
		t.Fatalf("linked from %d spans, truncated %v; want one",
			len(response.GetLinkedFrom()), response.GetLinkedFromTruncated())
	}
	if start := response.GetLinkedFrom()[0].GetStartTime().AsTime(); !start.Equal(f.start) {
		t.Errorf("linking span starts at %v, want its earliest copy's %v", start, f.start)
	}
}

func TestGetTraceBoundsTheSizeOfItsLinks(t *testing.T) {
	f := newQueryFixture(t)
	attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID)
	// The other trace's 50 spans link to the root, and the root links to each of them.
	for _, insert := range []struct {
		rows string
		args []any
	}{
		{
			`SELECT ?, ?, 'root', 'root', ?, arrayMap(n -> ?, range(50)), arrayMap(n -> toString(n), range(50)),
			arrayMap(n -> '', range(50)), arrayMap(n -> map(), range(50))`,
			[]any{f.start, knownTraceID, attrs, otherTraceID},
		},
		{
			`SELECT ? + toIntervalSecond(1 + number), ?, toString(number), repeat('n', 10000), ?, [?], ['root'], [''],
			[map()] FROM numbers(50)`,
			[]any{f.start, otherTraceID, attrs, knownTraceID},
		},
	} {
		if err := f.conn.Exec(t.Context(), "INSERT INTO otel_traces (Timestamp, TraceId, SpanId, SpanName, "+
			"ResourceAttributes, Links.TraceId, Links.SpanId, Links.TraceState, Links.Attributes) "+insert.rows,
			insert.args...); err != nil {
			t.Fatal(err)
		}
	}
	response := getKnownTrace(t, f)
	// 26 names of 10 kB fit in 256 KiB.
	if len(response.GetLinkedFrom()) != 26 || !response.GetLinkedFromTruncated() {
		t.Errorf("linked from %d spans, truncated %v; want 26 of 50",
			len(response.GetLinkedFrom()), response.GetLinkedFromTruncated())
	}
	if len(response.GetLinkedTo()) != 26 || !response.GetLinkedToTruncated() {
		t.Errorf("linked to %d spans, truncated %v; want 26 of 50",
			len(response.GetLinkedTo()), response.GetLinkedToTruncated())
	}
}

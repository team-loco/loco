package clickhouse

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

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
	}{
		{"workspace", testWorkspaceID, testEnvironmentID, nil, 7},
		{"resource", testWorkspaceID, testEnvironmentID, []string{testWorkerResourceID}, 1},
		{"separate workspace", testOtherWorkspaceID, testEnvironmentID, nil, 1},
		{"other environment", testWorkspaceID, testOtherEnvironmentID, nil, 1},
		{"unknown workspace", testUnknownWorkspaceID, testEnvironmentID, nil, 0},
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
			if len(response.GetSpans()) != tc.count {
				t.Fatalf("spans: %v", response)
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

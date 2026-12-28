package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	chClient "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/clickhouse/clickhousetest"
	"github.com/team-loco/loco/internal/clickhouse/migrations"
	"github.com/team-loco/loco/internal/logquery"
	rpcclient "github.com/team-loco/loco/internal/rpc"
)

const (
	tailLoopCancelDelay   = 100 * time.Millisecond
	tailLoopReturnLimit   = 500 * time.Millisecond
	tailTestEnvironment   = "66666666-7777-8888-9999-000000000000"
	tailTestWorkspace     = "11111111-2222-3333-4444-555555555555"
	tailTestBurstSize     = tailPageSize*2 + 1
	workspaceAttribute    = "loco.workspace.id"
	resourceAttribute     = "loco.resource.id"
	environmentAttribute  = "loco.environment.id"
	retentionAttribute    = "loco.retention.days"
	nodeAttribute         = "k8s.node.name"
	logsInsert            = "INSERT INTO otel_logs (Timestamp, Body, ResourceAttributes)"
	tracesInsert          = "INSERT INTO otel_traces (Timestamp, TraceId, SpanId, ResourceAttributes)"
	wholeTraceSpans       = 4
	resourceIsolationBody = "granted"
)

var errTailTestSend = errors.New("tail receiver disconnected")

// newTestClickHouse migrates a fresh database on the test ClickHouse and drops it when the test ends.
func newTestClickHouse(t *testing.T) *chClient.Client {
	t.Helper()
	db := clickhousetest.New(t, "service_")
	if err := migrations.Up(t.Context(), migrations.Config{DSN: db.DSN, Database: db.Name}); err != nil {
		t.Fatal(err)
	}
	client, err := chClient.NewClient(db.DSN, db.Name, observabilityTestConns, observabilityTestTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func insertLogs(
	t *testing.T,
	client *chClient.Client,
	timestamp time.Time,
	body string,
	attrs map[string]string,
	count int,
) {
	t.Helper()
	batch, err := client.Conn().PrepareBatch(t.Context(), logsInsert)
	if err != nil {
		t.Fatal(err)
	}
	attrs = maps.Clone(attrs)
	attrs[retentionAttribute] = "1"
	for range count {
		if err := batch.Append(timestamp, body, attrs); err != nil {
			t.Fatal(err)
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}
}

func TestTailLoopReturnsPromptlyWhenCanceledBetweenPolls(t *testing.T) {
	t.Parallel()
	server := NewObservabilityServer(newTestClickHouse(t), nil, nil, ObservabilityConfig{})
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(tailLoopCancelDelay, cancel)

	start := time.Now()
	err := tailLoop(ctx, logPoll(server), func() error { return nil })
	if err != nil {
		t.Fatalf("canceled tail = %v, want nil", err)
	}
	if elapsed := time.Since(start); elapsed > tailLoopReturnLimit {
		t.Fatalf("tail returned after %v, want under %v", elapsed, tailLoopReturnLimit)
	}
}

func TestTailPollSendsPagesAsBatchesThatResumeFromTheirCursor(t *testing.T) {
	t.Parallel()
	client := newTestClickHouse(t)
	server := NewObservabilityServer(client, nil, nil, ObservabilityConfig{})
	timestamp := time.Now().UTC().Add(-time.Minute)
	attrs := map[string]string{workspaceAttribute: tailTestWorkspace, environmentAttribute: tailTestEnvironment}
	insertLogs(t, client, timestamp, "same log", attrs, tailTestBurstSize)
	insertLogs(t, client, timestamp, "build log", map[string]string{workspaceAttribute: tailTestWorkspace}, 1)

	var batches []*observabilityv1.TailLogsResponse
	var sendErr error
	send := func(response *observabilityv1.TailLogsResponse) error {
		if sendErr != nil {
			return sendErr
		}
		batches = append(batches, response)
		return nil
	}
	cursor := chClient.NewTailCursor(chClient.TailLogs, timestamp)
	poll := func(ctx context.Context) (int, error) {
		return server.pollTailLogs(ctx, tailQuery(tailTestWorkspace, tailTestEnvironment, timestamp), cursor, send)
	}
	expect := func(want int) {
		t.Helper()
		sent, err := poll(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if sent != want {
			t.Fatalf("poll delivered %d entries, want %d", sent, want)
		}
	}
	expect(tailTestBurstSize)
	if want := []int{tailPageSize, tailPageSize, 1}; !slices.Equal(batchSizes(batches), want) {
		t.Fatalf("batch sizes = %v, want %v", batchSizes(batches), want)
	}
	expect(0)
	insertLogs(t, client, timestamp, "same log", attrs, 1)
	// A new tail resumed from the first batch's cursor sends the rest of the backlog and the new line.
	cursor, err := chClient.DecodeTailCursor(batches[0].GetCursor(), chClient.TailLogs, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	expect(tailPageSize + 2)
	expect(0)

	insertLogs(t, client, timestamp, "same log", attrs, 1)
	sendErr = errTailTestSend
	if _, err := poll(t.Context()); !errors.Is(err, errTailTestSend) {
		t.Fatalf("send error = %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := poll(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled poll error = %v", err)
	}
}

func batchSizes(batches []*observabilityv1.TailLogsResponse) []int {
	sizes := make([]int, len(batches))
	for i, batch := range batches {
		sizes[i] = len(batch.GetEntries())
	}
	return sizes
}

func TestTailPollDeliversLateRecordsAcrossMerges(t *testing.T) {
	t.Parallel()
	client := newTestClickHouse(t)
	server := NewObservabilityServer(client, nil, nil, ObservabilityConfig{})
	now := time.Now().UTC()
	since := now.Add(-time.Minute)
	attrs := map[string]string{workspaceAttribute: tailTestWorkspace}
	cursor := chClient.NewTailCursor(chClient.TailLogs, since)
	poll := func(want ...string) {
		t.Helper()
		var bodies []string
		_, err := server.pollTailLogs(
			t.Context(),
			tailQuery(tailTestWorkspace, "", since),
			cursor,
			func(response *observabilityv1.TailLogsResponse) error {
				for _, entry := range response.GetEntries() {
					bodies = append(bodies, entry.GetBody())
				}
				return nil
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(bodies, want) {
			t.Fatalf("tail records=%v, want %v", bodies, want)
		}
	}
	insertLogs(t, client, now, "first", attrs, 1)
	poll("first")
	insertLogs(t, client, since, "late", attrs, 1)
	poll("late")
	if err := client.Conn().Exec(t.Context(), "OPTIMIZE TABLE otel_logs FINAL"); err != nil {
		t.Fatal(err)
	}
	insertLogs(t, client, since.Add(time.Second), "late after a merge", attrs, 1)
	poll("late after a merge")
	poll()
}

func TestResourceReadersSeeOnlyTheirResourceInTheNamedWorkspace(t *testing.T) {
	t.Parallel()
	ch := newTestClickHouse(t)
	f := newObservabilityFixture(t)
	timestamp := time.Now().UTC().Add(-time.Minute)
	for _, row := range []struct {
		resource uuid.UUID
		body     string
	}{
		{f.resource, resourceIsolationBody},
		{f.otherResource, "ungranted"},
	} {
		attrs := map[string]string{workspaceAttribute: f.workspace.String(), resourceAttribute: row.resource.String()}
		insertLogs(t, ch, timestamp, row.body, attrs, 1)
	}
	client := f.client(t, ch)

	for _, tc := range []struct {
		workspace uuid.UUID
		want      []string
	}{
		{f.workspace, []string{resourceIsolationBody}},
		{f.otherWorkspace, []string{}},
	} {
		t.Run(tc.workspace.String(), func(t *testing.T) {
			response, err := client.QueryLogs(callerContext(t, resourceReader), &observabilityv1.QueryLogsRequest{
				Scope: &observabilityv1.Scope{
					WorkspaceId: tc.workspace.String(),
					ResourceIds: []string{f.resource.String()},
				},
				Params: &observabilityv1.QueryLogsParams{
					StartTime: timestamppb.New(timestamp),
					EndTime:   timestamppb.New(timestamp),
					PageSize:  2,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			got := make([]string, 0, len(response.GetEntries()))
			for _, entry := range response.GetEntries() {
				got = append(got, entry.GetBody())
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("bodies = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestCLIReadsATraceOfAnySize reads a trace whose spans take 20 MB through the CLI's client.
func TestCLIReadsATraceOfAnySize(t *testing.T) {
	t.Parallel()
	const storedSpans = 20_000
	ch := newTestClickHouse(t)
	f := newObservabilityFixture(t)
	if err := ch.Conn().Exec(t.Context(), `INSERT INTO otel_traces
		(Timestamp, TraceId, SpanId, ParentSpanId, ResourceAttributes, SpanAttributes)
		SELECT now64(9) - toIntervalMinute(1) + toIntervalMillisecond(number), ?, leftPad(hex(number + 1), 16, '0'),
			if(number = 0, '', leftPad('1', 16, '0')), map(?, ?, ?, '1'), map('payload', repeat('x', 1000))
		FROM numbers(?)`,
		observabilityTestTraceID, workspaceAttribute, f.workspace.String(), retentionAttribute, storedSpans,
	); err != nil {
		t.Fatal(err)
	}
	server := NewObservabilityServer(ch, f.authorizer, f.queries, observabilityTestConfig)
	httpServer := httptest.NewServer(observabilityTestHandler(server, f.callers))
	t.Cleanup(httpServer.Close)
	trace, err := rpcclient.ForHost(httpServer.URL, workspaceReader).Observability.GetTrace(
		t.Context(),
		&observabilityv1.GetTraceRequest{
			Scope:  &observabilityv1.Scope{WorkspaceId: f.workspace.String()},
			Params: &observabilityv1.GetTraceParams{TraceId: observabilityTestTraceID},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if kept := len(trace.GetSpans()); kept < 1000 || !trace.GetSpansTruncated() || trace.GetSpanCount() != storedSpans {
		t.Fatalf("read %d of %d spans, truncated %v; want over 1000 of %d",
			kept, trace.GetSpanCount(), trace.GetSpansTruncated(), storedSpans)
	}
}

// TestCLIReadsLogPagesOfAnySize reads and tails 2,000 lines of 5 kB through the CLI's client.
func TestCLIReadsLogPagesOfAnySize(t *testing.T) {
	t.Parallel()
	const lines = 2000
	ch := newTestClickHouse(t)
	f := newObservabilityFixture(t)
	start := time.Now().Add(-time.Minute)
	attrs := map[string]string{workspaceAttribute: f.workspace.String()}
	insertLogs(t, ch, start, strings.Repeat("x", 5000), attrs, lines)
	cfg := observabilityTestConfig
	cfg.Limits.MaxLimit = lines
	httpServer := httptest.NewServer(
		observabilityTestHandler(NewObservabilityServer(ch, f.authorizer, f.queries, cfg), f.callers),
	)
	t.Cleanup(httpServer.Close)
	client := rpcclient.ForHost(httpServer.URL, workspaceReader).Observability
	scope := &observabilityv1.Scope{WorkspaceId: f.workspace.String()}

	read := 0
	params := &observabilityv1.QueryLogsParams{
		StartTime: timestamppb.New(start.Add(-time.Minute)), EndTime: timestamppb.Now(), PageSize: lines,
	}
	for {
		page, err := client.QueryLogs(t.Context(), &observabilityv1.QueryLogsRequest{Scope: scope, Params: params})
		if err != nil {
			t.Fatal(err)
		}
		read += len(page.GetEntries())
		if params.PageToken = page.GetNextPageToken(); params.GetPageToken() == "" {
			break
		}
	}
	if read != lines {
		t.Errorf("read %d lines, want %d", read, lines)
	}

	stream, err := client.TailLogs(t.Context(), &observabilityv1.TailLogsRequest{
		Scope: scope, Params: &observabilityv1.TailLogsParams{StartTime: timestamppb.New(start.Add(-time.Minute))},
	})
	if err != nil {
		t.Fatal(err)
	}
	for tailed := 0; tailed < lines; {
		batch, err := stream.Receive()
		if err != nil {
			t.Fatalf("after %d tailed lines: %v", tailed, err)
		}
		tailed += len(batch.GetEntries())
	}
	if err := stream.Close(); err != nil {
		t.Error(err)
	}
}

func TestGetTraceReadsTheWholeTraceInTheWorkspace(t *testing.T) {
	t.Parallel()
	ch := newTestClickHouse(t)
	f := newObservabilityFixture(t)
	now := time.Now().Add(-time.Minute)
	batch, err := ch.Conn().PrepareBatch(t.Context(), tracesInsert)
	if err != nil {
		t.Fatal(err)
	}
	for _, workspace := range []uuid.UUID{f.workspace, f.otherWorkspace} {
		for i := range wholeTraceSpans {
			attrs := map[string]string{workspaceAttribute: workspace.String(), retentionAttribute: "1"}
			if appendErr := batch.Append(
				now,
				observabilityTestTraceID,
				fmt.Sprintf("%016x", i+1),
				attrs,
			); appendErr != nil {
				t.Fatal(appendErr)
			}
		}
	}
	if sendErr := batch.Send(); sendErr != nil {
		t.Fatal(sendErr)
	}
	client := f.client(t, ch)
	ctx := callerContext(t, workspaceReader)
	scope := &observabilityv1.Scope{WorkspaceId: f.workspace.String()}
	trace, err := client.GetTrace(
		ctx,
		&observabilityv1.GetTraceRequest{
			Params: &observabilityv1.GetTraceParams{
				TraceId: observabilityTestTraceID,
			},
			Scope: scope,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(trace.GetSpans()) != wholeTraceSpans {
		t.Fatalf("GetTrace returned %d spans, want the workspace's %d", len(trace.GetSpans()), wholeTraceSpans)
	}
	list, err := client.ListTraces(ctx, &observabilityv1.ListTracesRequest{
		Params: &observabilityv1.ListTracesParams{
			StartTime:         timestamppb.New(now),
			EndTime:           timestamppb.New(now),
			PageSize:          1,
			IncludeTotalCount: true,
		},
		Scope: scope,
	})
	if err != nil {
		t.Fatal(err)
	}
	if list.GetTotalCount() != 1 || len(list.GetSummaries()) != 1 ||
		list.GetSummaries()[0].GetSpanCount() != wholeTraceSpans {
		t.Fatalf("ListTraces: %v", list)
	}
	columns := &observabilityv1.ListTracesParams{
		StartTime:            timestamppb.New(now),
		EndTime:              timestamppb.New(now),
		TraceIds:             []string{observabilityTestTraceID},
		AttributeKeys:        []string{workspaceAttribute},
		IncludeAttributeKeys: true,
	}
	list, err = client.ListTraces(ctx, &observabilityv1.ListTracesRequest{Params: columns, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.GetSummaries()) != 1 ||
		list.GetSummaries()[0].GetAttributes()[workspaceAttribute] != f.workspace.String() ||
		!slices.Contains(list.GetSummaries()[0].GetAvailableAttributeKeys(), workspaceAttribute) {
		t.Fatalf("ListTraces attribute columns: %v", list)
	}
	columns.TraceIds = nil
	_, err = client.ListTraces(ctx, &observabilityv1.ListTracesRequest{Params: columns, Scope: scope})
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("ListTraces attribute columns without trace ids = %v, want invalid argument", err)
	}
	buckets, err := client.QueryTraceBuckets(ctx, &observabilityv1.QueryTraceBucketsRequest{
		Params: &observabilityv1.QueryTraceBucketsParams{
			StartTime:       timestamppb.New(now),
			EndTime:         timestamppb.New(now),
			IntervalSeconds: 60,
		},
		Scope: scope,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(buckets.GetBuckets()) != 1 || buckets.GetBuckets()[0].GetTraceCount() != 1 {
		t.Fatalf("QueryTraceBuckets: %v", buckets)
	}
}

// tailQuery is the query TailLogs polls for a workspace and environment from since.
func tailQuery(workspace, environment string, since time.Time) chClient.LogQuery {
	return chClient.LogQuery{WorkspaceID: workspace, EnvironmentID: environment, Start: since, Limit: tailPageSize}
}

func TestGetTraceResolvesLinkTargetsInTheWorkspace(t *testing.T) {
	t.Parallel()
	ch := newTestClickHouse(t)
	f := newObservabilityFixture(t)
	now := time.Now().Add(-time.Minute)
	ownTrace, otherTrace := strings.Repeat("1", 32), strings.Repeat("2", 32)
	batch, err := ch.Conn().PrepareBatch(t.Context(), "INSERT INTO otel_traces (Timestamp, TraceId, SpanId, SpanName, "+
		"ResourceAttributes, Links.TraceId, Links.SpanId, Links.TraceState, Links.Attributes)")
	if err != nil {
		t.Fatal(err)
	}
	for _, span := range []struct {
		trace, name string
		workspace   uuid.UUID
		links       []string
	}{
		{observabilityTestTraceID, "consume", f.workspace, []string{ownTrace, otherTrace}},
		{ownTrace, "publish", f.workspace, nil},
		{otherTrace, "foreign publish", f.otherWorkspace, nil},
	} {
		attrs := map[string]string{workspaceAttribute: span.workspace.String(), retentionAttribute: "1"}
		spanIDs := slices.Repeat([]string{"0000000000000001"}, len(span.links))
		if appendErr := batch.Append(
			now, span.trace, "0000000000000001", span.name, attrs,
			span.links, spanIDs, make([]string, len(span.links)), make([]map[string]string, len(span.links)),
		); appendErr != nil {
			t.Fatal(appendErr)
		}
	}
	if sendErr := batch.Send(); sendErr != nil {
		t.Fatal(sendErr)
	}
	trace, err := f.client(t, ch).GetTrace(callerContext(t, workspaceReader), &observabilityv1.GetTraceRequest{
		Params: &observabilityv1.GetTraceParams{TraceId: observabilityTestTraceID},
		Scope:  &observabilityv1.Scope{WorkspaceId: f.workspace.String()},
	})
	if err != nil {
		t.Fatal(err)
	}
	linkedTo := trace.GetLinkedTo()
	if len(linkedTo) != 1 || linkedTo[0].GetName() != "publish" {
		t.Fatalf("linked to = %v, want only the workspace's target", linkedTo)
	}
}

func TestQueryAndTailLogsApplyEveryQueryAlike(t *testing.T) {
	t.Parallel()
	ch := newTestClickHouse(t)
	f := newObservabilityFixture(t)
	const (
		traceA = "0123456789abcdef0123456789abcdef"
		traceB = "fedcba9876543210fedcba9876543210"
		web1   = `{"msg":"web get","user":{"id":"42"},"roles":["admin"]}`
		web2   = `{"msg":"web post","user":{"id":"7"}}`
		worker = "worker error timeout"
	)
	at := time.Now().UTC().Add(-time.Minute)
	batch, err := ch.Conn().PrepareBatch(
		t.Context(),
		"INSERT INTO otel_logs (Timestamp, SeverityText, Body, ResourceAttributes, TraceId, LogAttributes)",
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		body, severity, trace, team, pod, region string
		resource                                 uuid.UUID
		attributes                               map[string]string
	}{
		{web1, "INFO", traceA, "a", "web-1", "us-central-1", f.resource, map[string]string{
			"method": "GET", "status": "200", "a=b": "c",
		}},
		{web2, "DEBUG", traceB, "b", "web-2", "de-he-1", f.resource, map[string]string{
			"method": "POST", "status": "503", "path": "/api/orders", "team": "b-log", "a": "b=c",
		}},
		{worker, "ERROR", "", "a", "worker-1", "us-west-2", f.otherResource, map[string]string{}},
	} {
		attrs := map[string]string{
			workspaceAttribute: f.workspace.String(), resourceAttribute: row.resource.String(),
			retentionAttribute: "1", "team": row.team, replicaAttribute: row.pod, "loco.region": row.region,
		}
		if appendErr := batch.Append(at, row.severity, row.body, attrs, row.trace, row.attributes); appendErr != nil {
			t.Fatal(appendErr)
		}
	}
	if sendErr := batch.Send(); sendErr != nil {
		t.Fatal(sendErr)
	}
	cfg := observabilityTestConfig
	cfg.Limits.MaxLimit = 100
	client := observabilityTestClient(t, NewObservabilityServer(ch, f.authorizer, f.queries, cfg), f.callers)

	for query, want := range map[string][]string{
		"":                                 {web1, web2, worker},
		"trace:" + strings.ToUpper(traceA): {web1},
		"-trace:" + traceA:                 {web2, worker},
		"method:GET OR method:POST":        {web1, web2},
		"-method:GET":                      {web2, worker},
		"status:>=500":                     {web2},
		"status:200..299":                  {web1},
		"-status:>=500":                    {web1, worker},
		"level:debug":                      {web2},
		"-level:info":                      {web2, worker},
		"resource:WEB":                     {web1, web2},
		"-resource:work*":                  {web1, web2},
		"resource:missing":                 {},
		"region:US-*":                      {web1, worker},
		"-region:us-*":                     {web2},
		"replica:web-*":                    {web1, web2},
		"@user.id:42":                      {web1},
		"-@user.id:42":                     {web2, worker},
		"@user.id:>10":                     {web1},
		"@roles[0]:admin":                  {web1},
		"@msg:web*":                        {web1, web2},
		`@nickname:""`:                     {},
		`-@nickname:""`:                    {web1, web2, worker},
		"user.id:42":                       {},
		"team:a":                           {web1, worker},
		"team:b":                           {},
		"team:b-log":                       {web2},
		"a:b=c":                            {web2},
		"timeout":                          {worker},
		`"web post"`:                       {web2},
		"path:/api/*":                      {web2},
		"(level:error OR level:debug) -path:/api/*": {worker},
		"level:info OR level:debug -method:POST":    {web1},
		"level:error level:debug":                   {},
		"(level:error OR level:debug)":              {web2, worker},
	} {
		t.Run(query, func(t *testing.T) {
			t.Parallel()
			ctx := callerContext(t, workspaceReader)
			sorted := slices.Sorted(slices.Values(want))
			queried, err := client.QueryLogs(ctx, &observabilityv1.QueryLogsRequest{
				Scope: &observabilityv1.Scope{WorkspaceId: f.workspace.String()},
				Params: &observabilityv1.QueryLogsParams{
					StartTime:         timestamppb.New(at),
					EndTime:           timestamppb.New(at),
					PageSize:          100,
					Query:             query,
					IncludeTotalCount: true,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := queried.GetTotalCount(); got != int64(len(want)) {
				t.Errorf("QueryLogs total_count = %d, want %d", got, len(want))
			}
			if got := logBodies(queried.GetEntries()); !slices.Equal(got, sorted) {
				t.Errorf("QueryLogs bodies = %v, want %v", got, sorted)
			}
			stream, err := client.TailLogs(ctx, &observabilityv1.TailLogsRequest{
				Scope: &observabilityv1.Scope{WorkspaceId: f.workspace.String()},
				Params: &observabilityv1.TailLogsParams{
					StartTime: timestamppb.New(at),
					Query:     query,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			var tailed []*observabilityv1.LogEntry
			for {
				message, receiveErr := stream.Receive()
				if receiveErr != nil {
					t.Fatal(receiveErr)
				}
				if len(message.GetEntries()) == 0 {
					break
				}
				tailed = append(tailed, message.GetEntries()...)
			}
			if got := logBodies(tailed); !slices.Equal(got, sorted) {
				t.Errorf("TailLogs bodies = %v, want %v", got, sorted)
			}
		})
	}
}

func TestListTracesAndBucketsApplyEveryQueryAlike(t *testing.T) {
	t.Parallel()
	ch := newTestClickHouse(t)
	f := newObservabilityFixture(t)
	const (
		traceA = "0123456789abcdef0123456789abcdef"
		traceB = "fedcba9876543210fedcba9876543210"
		userID = "user.id"
	)
	at := time.Now().UTC().Add(-time.Minute)
	batch, err := ch.Conn().PrepareBatch(t.Context(), "INSERT INTO otel_traces "+
		"(Timestamp, TraceId, SpanId, ParentSpanId, SpanName, Duration, StatusCode, ResourceAttributes, SpanAttributes)")
	if err != nil {
		t.Fatal(err)
	}
	for _, span := range []struct {
		trace, id, parent, name, status string
		duration                        time.Duration
		resource                        uuid.UUID
		attributes                      map[string]string
	}{
		{traceA, "a1", "", "GET /cart", "", 200 * time.Millisecond, f.resource, map[string]string{userID: "42"}},
		{traceA, "a2", "a1", "SELECT carts", spanError, 300 * time.Millisecond, f.otherResource, map[string]string{
			"db.system": "postgres",
		}},
		{traceB, "b1", "", "POST /orders", "", 50 * time.Millisecond, f.resource, map[string]string{userID: "7"}},
	} {
		attrs := map[string]string{
			workspaceAttribute: f.workspace.String(),
			resourceAttribute:  span.resource.String(),
			retentionAttribute: "1",
		}
		if appendErr := batch.Append(
			at, span.trace, span.id, span.parent, span.name, uint64(span.duration), span.status, attrs, span.attributes,
		); appendErr != nil {
			t.Fatal(appendErr)
		}
	}
	if sendErr := batch.Send(); sendErr != nil {
		t.Fatal(sendErr)
	}
	cfg := observabilityTestConfig
	cfg.Limits.MaxLimit = 100
	client := observabilityTestClient(t, NewObservabilityServer(ch, f.authorizer, f.queries, cfg), f.callers)
	scope := &observabilityv1.Scope{WorkspaceId: f.workspace.String()}
	for query, want := range map[string][]string{
		"":                                    {traceA, traceB},
		"status:error":                        {traceA},
		"-status:error":                       {traceB},
		"duration:>100":                       {traceA},
		"duration:10..100":                    {traceB},
		"db.system:postgres":                  {traceA},
		"-db.system:postgres":                 {traceB},
		"user.id:42 OR user.id:7":             {traceA, traceB},
		"resource:WORKER":                     {traceA},
		"-resource:worker":                    {traceB},
		"cart":                                {traceA},
		"trace:" + strings.ToUpper(traceA):    {traceA},
		"(status:error OR orders) -user.id:7": {traceA},
	} {
		t.Run(query, func(t *testing.T) {
			t.Parallel()
			ctx := callerContext(t, workspaceReader)
			list, err := client.ListTraces(ctx, &observabilityv1.ListTracesRequest{
				Params: &observabilityv1.ListTracesParams{
					StartTime: timestamppb.New(at),
					EndTime:   timestamppb.New(at),
					Query:     query,
					PageSize:  100,
				},
				Scope: scope,
			})
			if err != nil {
				t.Fatal(err)
			}
			got := make([]string, 0, len(list.GetSummaries()))
			for _, summary := range list.GetSummaries() {
				got = append(got, summary.GetTraceId())
			}
			if slices.Sort(got); !slices.Equal(got, want) {
				t.Errorf("ListTraces = %v, want %v", got, want)
			}
			buckets, err := client.QueryTraceBuckets(ctx, &observabilityv1.QueryTraceBucketsRequest{
				Params: &observabilityv1.QueryTraceBucketsParams{
					StartTime:       timestamppb.New(at),
					EndTime:         timestamppb.New(at),
					Query:           query,
					IntervalSeconds: 60,
				},
				Scope: scope,
			})
			if err != nil {
				t.Fatal(err)
			}
			if count := buckets.GetTotal().GetTraceCount(); count != uint64(len(want)) {
				t.Errorf("QueryTraceBuckets counts %d traces, want %d", count, len(want))
			}
		})
	}
}

func TestLogQuerySyntaxErrorsAreInvalidArgument(t *testing.T) {
	t.Parallel()
	ch := newTestClickHouse(t)
	f := newObservabilityFixture(t)
	client := f.client(t, ch)
	ctx := callerContext(t, workspaceReader)
	now := timestamppb.Now()
	_, queryErr := client.QueryLogs(ctx, &observabilityv1.QueryLogsRequest{
		Scope: &observabilityv1.Scope{WorkspaceId: f.workspace.String()},
		Params: &observabilityv1.QueryLogsParams{
			StartTime: now,
			EndTime:   now,
			Query:     "path:/a:b",
		},
	})
	stream, err := client.TailLogs(ctx, &observabilityv1.TailLogsRequest{
		Scope: &observabilityv1.Scope{WorkspaceId: f.workspace.String()},
		Params: &observabilityv1.TailLogsParams{
			Query: "(level:error",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	_, tailErr := stream.Receive()
	scope := &observabilityv1.Scope{WorkspaceId: f.workspace.String()}
	_, listErr := client.ListTraces(ctx, &observabilityv1.ListTracesRequest{
		Params: &observabilityv1.ListTracesParams{
			StartTime: now,
			EndTime:   now,
			Query:     "checkout @user.id:42",
		},
		Scope: scope,
	})
	_, bucketsErr := client.QueryTraceBuckets(ctx, &observabilityv1.QueryTraceBucketsRequest{
		Params: &observabilityv1.QueryTraceBucketsParams{
			StartTime:       now,
			EndTime:         now,
			Query:           "duration:>",
			IntervalSeconds: 60,
		},
		Scope: scope,
	})
	_, metricsErr := client.QueryMetrics(ctx, &observabilityv1.QueryMetricsRequest{
		Scope: scope,
		Params: &observabilityv1.QueryMetricsParams{
			StartTime: now, EndTime: now, MetricName: sharedMetric, IntervalSeconds: 60, Aggregation: sumAggregation,
			Query: "resource:web timeout",
		},
	})
	_, requestsErr := client.QueryRequestMetrics(ctx, &observabilityv1.QueryRequestMetricsRequest{
		WorkspaceId: f.workspace.String(), EnvironmentId: testEnvironmentIDForRequestMetrics,
		ResourceIds: []string{f.resource.String()},
		StartTime:   now, EndTime: now, IntervalSeconds: 60, Query: "(resource:web",
	})
	_, longErr := client.QueryTraceBuckets(ctx, &observabilityv1.QueryTraceBucketsRequest{
		Params: &observabilityv1.QueryTraceBucketsParams{
			StartTime:       now,
			EndTime:         now,
			Query:           strings.Repeat("a", logquery.MaxLength+1),
			IntervalSeconds: 60,
		},
		Scope: scope,
	})
	for rpc, tc := range map[string]struct {
		err      error
		message  string
		position string
	}{
		"a long query": {longErr, "query is longer than 4096 bytes", "1"},
		metricsRPC:     {metricsErr, "metrics have no message to search; filter by key:value", "14"},
		requestsRPC:    {requestsErr, "unclosed (", "1"},
		"QueryLogs":    {queryErr, "quote values that contain :", "6"},
		"TailLogs":     {tailErr, "unclosed (", "1"},
		"ListTraces": {
			listErr, "spans have no message; write span attributes as key:value", "10",
		},
		"QueryTraceBuckets": {bucketsErr, `expected a number, got ""`, "11"},
	} {
		if got, want := querySyntaxDetails(t, tc.err), tc.message+" at "+tc.position; got != want {
			t.Errorf("%s details = %q, want %q", rpc, got, want)
		}
		connectErr, _ := errors.AsType[*connect.Error](tc.err)
		if want := tc.message + " at position " + tc.position; connectErr.Message() != want {
			t.Errorf("%s message = %q, want %q", rpc, connectErr.Message(), want)
		}
	}
}

func TestListTracesRejectsAnInvalidPageToken(t *testing.T) {
	t.Parallel()
	ch := newTestClickHouse(t)
	f := newObservabilityFixture(t)
	client := f.client(t, ch)
	now := timestamppb.Now()
	_, err := client.ListTraces(callerContext(t, workspaceReader), &observabilityv1.ListTracesRequest{
		Params: &observabilityv1.ListTracesParams{
			StartTime: now,
			EndTime:   now,
			PageToken: "not a token",
		},
		Scope: &observabilityv1.Scope{WorkspaceId: f.workspace.String()},
	})
	connectErr, _ := errors.AsType[*connect.Error](err)
	if connect.CodeOf(err) != connect.CodeInvalidArgument || connectErr.Message() != publicInvalidPageToken {
		t.Fatalf("ListTraces with an invalid page token: %v, want InvalidArgument %q", err, publicInvalidPageToken)
	}
}

func TestListTracesPagesLongOperationNames(t *testing.T) {
	t.Parallel()
	ch := newTestClickHouse(t)
	f := newObservabilityFixture(t)
	client := f.client(t, ch)
	ctx := callerContext(t, workspaceReader)
	name := "GET /" + strings.Repeat("long-operation/", 20)
	now := time.Now().UTC().Add(-time.Minute)
	insert := func(id int) {
		t.Helper()
		batch, err := ch.Conn().PrepareBatch(t.Context(),
			"INSERT INTO otel_traces (Timestamp, TraceId, SpanId, SpanName, ResourceAttributes)")
		if err != nil {
			t.Fatal(err)
		}
		if err := batch.Append(now, fmt.Sprintf("%032x", id), "root", name,
			map[string]string{workspaceAttribute: f.workspace.String(), retentionAttribute: "1"}); err != nil {
			t.Fatal(err)
		}
		if err := batch.Send(); err != nil {
			t.Fatal(err)
		}
	}
	insert(16)
	insert(32)
	req := &observabilityv1.ListTracesRequest{
		Params: &observabilityv1.ListTracesParams{
			StartTime:         timestamppb.New(now),
			EndTime:           timestamppb.New(now),
			PageSize:          1,
			OrderBy:           observabilityv1.TraceOrder_TRACE_ORDER_OPERATION,
			IncludeTotalCount: true,
		},
		Scope: &observabilityv1.Scope{WorkspaceId: f.workspace.String()},
	}
	first, err := client.ListTraces(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.GetSummaries()) != 1 || first.GetSummaries()[0].GetTraceId() != fmt.Sprintf("%032x", 16) {
		t.Fatalf("first page: %v", first)
	}
	insert(8)
	req.Params.PageToken = first.GetNextPageToken()
	second, err := client.ListTraces(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.GetSummaries()) != 1 || second.GetSummaries()[0].GetTraceId() != fmt.Sprintf("%032x", 32) {
		t.Fatalf("second page after late arrival: %v", second)
	}
	if second.GetTotalCount() != 3 {
		t.Fatalf("whole-range count after late arrival: %v", second)
	}
	t.Logf("synthetic same-name traces: page1=%s late=%032x page2=%s count=%d",
		first.GetSummaries()[0].GetTraceId(), 8, second.GetSummaries()[0].GetTraceId(), second.GetTotalCount())
}

func logBodies(entries []*observabilityv1.LogEntry) []string {
	bodies := make([]string, 0, len(entries))
	for _, entry := range entries {
		bodies = append(bodies, entry.GetBody())
	}
	slices.Sort(bodies)
	return bodies
}

// tailChildSpan names the child spans trace tail tests store.
const tailChildSpan = "SELECT orders"

// spanRow is one span a trace tail test stores.
type spanRow struct {
	at                  time.Time
	trace, span, parent string
	name                string
}

// traceTailFixture stores spans in a fresh ClickHouse and polls trace tails at a test clock that
// moves past tailTraceHold per poll.
type traceTailFixture struct {
	t       *testing.T
	client  *chClient.Client
	clock   time.Time
	batches []*observabilityv1.TailTracesResponse
}

func newTraceTailFixture(t *testing.T) *traceTailFixture {
	t.Helper()
	return &traceTailFixture{t: t, client: newTestClickHouse(t), clock: time.Now().UTC()}
}

func (f *traceTailFixture) insert(spans ...spanRow) {
	f.t.Helper()
	batch, err := f.client.Conn().PrepareBatch(f.t.Context(),
		"INSERT INTO otel_traces (Timestamp, TraceId, SpanId, ParentSpanId, SpanName, ResourceAttributes)")
	if err != nil {
		f.t.Fatal(err)
	}
	attrs := map[string]string{workspaceAttribute: tailTestWorkspace, retentionAttribute: "30"}
	for _, span := range spans {
		if err := batch.Append(span.at, span.trace, span.span, span.parent, span.name, attrs); err != nil {
			f.t.Fatal(err)
		}
	}
	if err := batch.Send(); err != nil {
		f.t.Fatal(err)
	}
}

func (f *traceTailFixture) tail(cursor *chClient.TailCursor) *traceTail {
	return newTraceTail(
		f.client, &observabilityv1.Scope{WorkspaceId: tailTestWorkspace}, chClient.TraceFilter{}, cursor,
		func(response *observabilityv1.TailTracesResponse) error {
			f.batches = append(f.batches, response)
			return nil
		},
	)
}

// poll polls tail at the next tick and returns the traces it sent, each as its ID's first character
// and its root span's name.
func (f *traceTailFixture) poll(tail *traceTail) []string {
	f.t.Helper()
	f.clock = f.clock.Add(tailTraceHold + time.Second)
	first := len(f.batches)
	if _, err := tail.poll(f.t.Context(), f.clock); err != nil {
		f.t.Fatal(err)
	}
	roots := []string{}
	for _, batch := range f.batches[first:] {
		for _, summary := range batch.GetSummaries() {
			roots = append(roots, summary.GetTraceId()[:1]+" "+summary.GetRootSpanName())
		}
	}
	return roots
}

func (f *traceTailFixture) expect(tail *traceTail, want ...string) {
	f.t.Helper()
	if got := f.poll(tail); !slices.Equal(got, append([]string{}, want...)) {
		f.t.Fatalf("sent %q, want %q", got, want)
	}
}

func traceID(first string) string { return strings.Repeat(first, 32) }

func TestTailTracesSendsEachTraceOnceWhateverOrderItsSpansArrive(t *testing.T) {
	t.Parallel()
	f := newTraceTailFixture(t)
	now := f.clock
	tail := f.tail(chClient.NewTailCursor(chClient.TailTraces, now.Add(-time.Hour)))
	// A trace waits tailTraceHold after its first span, so its root stored a poll later still names it.
	f.insert(spanRow{now.Add(-2 * time.Second), traceID("a"), "000000000000000a", "0000000000000001", tailChildSpan})
	f.expect(tail)
	f.insert(spanRow{now.Add(-3 * time.Second), traceID("a"), "0000000000000001", "", "GET /a"})
	f.expect(tail, "a GET /a")
	resumeAfterA := f.batches[len(f.batches)-1].GetCursor()

	// A span of a trace already sent does not send it again; a trace stored minutes after it started
	// is sent once its first span is stored.
	f.insert(
		spanRow{now.Add(-time.Second), traceID("a"), "000000000000000b", "0000000000000001", tailChildSpan},
		spanRow{now.Add(-2 * time.Minute), traceID("b"), "0000000000000002", "", "GET /b"},
	)
	f.expect(tail)
	f.expect(tail, "b GET /b")
	f.expect(tail)

	resumed := f.tail(mustDecodeTailCursor(t, resumeAfterA))
	f.expect(resumed)
	f.expect(resumed, "b GET /b")
}

func TestTailTracesResumeResendsTheTracesItHeld(t *testing.T) {
	t.Parallel()
	f := newTraceTailFixture(t)
	now := f.clock
	tail := f.tail(chClient.NewTailCursor(chClient.TailTraces, now.Add(-time.Hour)))
	f.insert(spanRow{now.Add(-time.Second), traceID("c"), "0000000000000003", "", "GET /c"})
	f.expect(tail)
	if err := tail.heartbeat(); err != nil {
		t.Fatal(err)
	}
	// The tail ends while it holds the trace; one resumed from its last cursor sends it.
	resumed := f.tail(mustDecodeTailCursor(t, f.batches[len(f.batches)-1].GetCursor()))
	f.expect(resumed)
	f.expect(resumed, "c GET /c")
}

func TestTailTracesReadsEveryPageAndSendsABacklogBeforeItsHoldEnds(t *testing.T) {
	t.Parallel()
	f := newTraceTailFixture(t)
	now := f.clock
	traces := (tailMaxHeldPages+1)*tailPageSize + 1
	spans := make([]spanRow, traces)
	for i := range spans {
		spans[i] = spanRow{now.Add(-time.Minute), fmt.Sprintf("%032x", i+1), "0000000000000001", "", "GET /"}
	}
	f.insert(spans...)
	tail := f.tail(chClient.NewTailCursor(chClient.TailTraces, now.Add(-time.Hour)))
	// One poll reads all six pages and sends the two oldest, keeping tailMaxHeldPages held.
	if got := len(f.poll(tail)); got != 2*tailPageSize {
		t.Fatalf("first poll sent %d traces, want %d", got, 2*tailPageSize)
	}
	if got := len(f.poll(tail)); got != traces-2*tailPageSize {
		t.Fatalf("second poll sent %d traces, want %d", got, traces-2*tailPageSize)
	}
	f.expect(tail)
}

func TestTailTracesSendsAHeartbeatDuringALongQuietRead(t *testing.T) {
	t.Parallel()
	f := newTraceTailFixture(t)
	now := f.clock
	spans := make([]spanRow, tailPageSize+1)
	for i := range spans {
		spans[i] = spanRow{now.Add(-time.Minute), fmt.Sprintf("%032x", i+1), "0000000000000001", "", "GET /"}
	}
	f.insert(spans...)
	start := chClient.NewTailCursor(chClient.TailTraces, now.Add(-time.Hour))

	// A tail that just opened reads both pages and holds them, sending nothing.
	f.expect(f.tail(mustDecodeTailCursor(t, start.Encode())))
	if len(f.batches) != 0 {
		t.Fatalf("new tail sent %d batches, want none", len(f.batches))
	}

	// A tail that has sent nothing for tailHeartbeatInterval sends a heartbeat after the first page,
	// with the cursor it started from, since it still holds that page.
	quiet := f.tail(mustDecodeTailCursor(t, start.Encode()))
	quiet.lastSent = time.Now().Add(-tailHeartbeatInterval)
	f.expect(quiet)
	if len(f.batches) != 1 || f.batches[0].GetCursor() != quiet.sent {
		t.Fatalf("quiet tail sent %v, want one heartbeat with cursor %q", f.batches, quiet.sent)
	}
}

func TestTailTracesSendsATraceOnceAcrossDatePartitions(t *testing.T) {
	t.Parallel()
	f := newTraceTailFixture(t)
	midnight := f.clock.Truncate(24 * time.Hour)
	// The tail's start trails its polls by tailLateness, so the polls run just after midnight.
	f.clock = midnight
	tail := f.tail(chClient.NewTailCursor(chClient.TailTraces, midnight.Add(-time.Hour)))
	f.insert(spanRow{midnight.Add(-time.Second), traceID("d"), "0000000000000004", "", "GET /d"})
	f.expect(tail)
	f.expect(tail, "d GET /d")
	f.insert(spanRow{midnight.Add(time.Second), traceID("d"), "0000000000000005", "0000000000000004", tailChildSpan})
	f.expect(tail)
	f.expect(tail)
}

func mustDecodeTailCursor(t *testing.T, value string) *chClient.TailCursor {
	t.Helper()
	cursor, err := chClient.DecodeTailCursor(value, chClient.TailTraces, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return cursor
}

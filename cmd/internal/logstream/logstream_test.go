package logstream

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/team-loco/loco/internal/rpc"
	"github.com/team-loco/loco/internal/rpc/rpctest"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectinprocess"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/gen/go/loco/observability/v1/observabilityv1connect"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var base = time.Date(2026, 10, 7, 6, 0, 0, 0, time.UTC)

type fakeProxy struct {
	observabilityv1connect.UnimplementedObservabilityServiceHandler

	mu       sync.Mutex
	entries  []*observabilityv1.LogEntry
	pageSize int
	tails    []*observabilityv1.TailLogsRequest
	queries  []*observabilityv1.QueryLogsRequest
	auth     []string
}

func entry(second int, body string) *observabilityv1.LogEntry {
	ts := base.Add(time.Duration(second) * time.Second)
	return &observabilityv1.LogEntry{Timestamp: timestamppb.New(ts), Body: body}
}

func (p *fakeProxy) QueryLogs(
	ctx context.Context,
	req *observabilityv1.QueryLogsRequest,
) (*observabilityv1.QueryLogsResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queries = append(p.queries, req)
	info, _ := connect.CallInfoForServerContext(ctx)
	p.auth = append(p.auth, info.RequestHeader().Get("Authorization"))
	entries := slices.Clone(p.entries)
	if req.GetParams().GetOrder() == observabilityv1.LogOrder_LOG_ORDER_NEWEST_FIRST {
		slices.Reverse(entries)
	}
	offset := 0
	if req.GetParams().GetPageToken() != "" {
		offset = p.pageSize
	}
	end := len(entries)
	next := ""
	if p.pageSize > 0 && offset == 0 && end > p.pageSize {
		end = p.pageSize
		next = "page-2"
	}
	return &observabilityv1.QueryLogsResponse{Entries: entries[offset:end], NextPageToken: next}, nil
}

func (p *fakeProxy) TailLogs(
	ctx context.Context,
	req *observabilityv1.TailLogsRequest,
	stream observabilityv1connect.ObservabilityServiceTailLogsServerStream,
) error {
	p.mu.Lock()
	p.tails = append(p.tails, req)
	first := len(p.tails) == 1
	p.mu.Unlock()
	batch := &observabilityv1.TailLogsResponse{
		Entries: []*observabilityv1.LogEntry{entry(1, "backfilled"), entry(5, "tailed")},
		Cursor:  "after-tailed",
	}
	if !first {
		batch = &observabilityv1.TailLogsResponse{Entries: []*observabilityv1.LogEntry{entry(6, "after reconnect")}}
	}
	if err := stream.Send(batch); err != nil {
		return err
	}
	if first {
		return nil
	}
	<-ctx.Done()
	return nil
}

func newClient(proxy observabilityv1connect.ObservabilityServiceHandler) *Client {
	server := connect.NewServer()
	observabilityv1connect.RegisterObservabilityServiceHandler(server, proxy)
	transport := connectinprocess.New(server)
	client := connect.NewClient(transport, rpc.BearerInterceptor("token"))
	return &Client{Observability: observabilityv1connect.NewObservabilityServiceClient(client)}
}

func collect(entries *[]string) Emit {
	return func(e *observabilityv1.LogEntry) error {
		*entries = append(*entries, e.GetBody())
		return nil
	}
}

func TestBackfillQueriesOneRegionalBackendAndKeepsTheLastLines(t *testing.T) {
	proxy := &fakeProxy{
		entries: []*observabilityv1.LogEntry{
			entry(0, "east 0"),
			entry(1, "west 1"),
			entry(2, "east 2"),
			entry(3, "west 3"),
		},
	}
	client := newClient(proxy)
	filter := Filter{Scope: &observabilityv1.Scope{WorkspaceId: "ws", ResourceIds: []string{"r"}}}
	var all []string
	if err := client.Backfill(t.Context(), filter, base, base.Add(time.Hour), 0, collect(&all)); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(all, []string{"east 0", "west 1", "east 2", "west 3"}) {
		t.Fatalf("entries = %v", all)
	}
	if len(proxy.queries) != 1 {
		t.Fatalf("queries = %d, want one regional request", len(proxy.queries))
	}
	var last []string
	if err := client.Backfill(t.Context(), filter, base, base.Add(time.Hour), 2, collect(&last)); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(last, []string{"east 2", "west 3"}) {
		t.Fatalf("last = %v", last)
	}
}

func TestBackfillFollowsCursorsAndClampsTheRange(t *testing.T) {
	proxy := &fakeProxy{
		entries:  []*observabilityv1.LogEntry{entry(0, "a"), entry(1, "b"), entry(2, "c")},
		pageSize: 2,
	}
	client := newClient(proxy)
	filter := BuildFilter("ws", "build-1")
	end := base.Add(48 * time.Hour)

	var got []string
	if err := client.Backfill(t.Context(), filter, base, end, 0, collect(&got)); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if want := []string{"a", "b", "c"}; !slices.Equal(got, want) {
		t.Fatalf("entries = %v, want %v", got, want)
	}
	if len(proxy.queries) != 2 {
		t.Fatalf("%d queries, want 2 pages", len(proxy.queries))
	}
	var last []string
	if err := client.Backfill(t.Context(), filter, base, end, 3, collect(&last)); err != nil {
		t.Fatalf("backfill the last 3 lines: %v", err)
	}
	if !slices.Equal(last, got) {
		t.Fatalf("last 3 lines = %v, want %v from a short page and the next", last, got)
	}
	first := proxy.queries[0]
	if span := first.GetParams().
		GetEndTime().
		AsTime().
		Sub(first.GetParams().GetStartTime().AsTime()); span != MaxRange {
		t.Fatalf("queried %s, want the range clamped to %s", span, MaxRange)
	}
	if first.GetParams().GetQuery() != `build:"build-1"` || first.GetScope().GetWorkspaceId() != "ws" {
		t.Fatalf("query = %v, want the build's query and workspace", first)
	}
	if proxy.auth[0] != "Bearer token" {
		t.Fatalf("authorization = %q", proxy.auth[0])
	}
}

func TestBackfillLeavesPageSizesToTheAPIAndTrimsTheLastPage(t *testing.T) {
	proxy := &fakeProxy{
		entries:  []*observabilityv1.LogEntry{entry(0, "a"), entry(1, "b"), entry(2, "c")},
		pageSize: 2,
	}
	client := newClient(proxy)
	filter := BuildFilter("ws", "build-1")

	var got []string
	if err := client.Backfill(t.Context(), filter, base, base.Add(time.Hour), 3, collect(&got)); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if want := []string{"a", "b", "c"}; !slices.Equal(got, want) {
		t.Fatalf("entries = %v, want %v", got, want)
	}
	if len(proxy.queries) != 2 {
		t.Fatalf("%d queries, want 2 pages", len(proxy.queries))
	}
	for _, query := range proxy.queries {
		if query.GetParams().GetPageSize() != 0 {
			t.Fatalf("page size = %d, want the API's default", query.GetParams().GetPageSize())
		}
	}

	got = nil
	if err := client.Backfill(t.Context(), filter, base, base.Add(time.Hour), 1, collect(&got)); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if want := []string{"c"}; !slices.Equal(got, want) {
		t.Fatalf("entries = %v, want %v", got, want)
	}
}

func TestTailSkipsBackfilledEntriesAndReconnects(t *testing.T) {
	proxy := &fakeProxy{}
	client := newClient(proxy)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var mu sync.Mutex
	var got []string
	emit := func(e *observabilityv1.LogEntry) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, e.GetBody())
		if len(got) == 2 {
			cancel()
		}
		return nil
	}
	filter := Filter{Scope: &observabilityv1.Scope{WorkspaceId: "ws"}}
	if err := client.Tail(ctx, filter, base.Add(time.Second), emit); err != nil {
		t.Fatalf("tail: %v", err)
	}
	if want := []string{"tailed", "after reconnect"}; !slices.Equal(got, want) {
		t.Fatalf("entries = %v, want %v", got, want)
	}
	if len(proxy.tails) != 2 {
		t.Fatalf("%d tails, want a reconnect", len(proxy.tails))
	}
	if first := proxy.tails[0].GetParams(); first.GetCursor() != "" ||
		!first.GetStartTime().AsTime().Equal(base.Add(time.Second)) {
		t.Fatalf("first tail params = %v, want the start time", first)
	}
	if resumed := proxy.tails[1].GetParams(); resumed.GetCursor() != "after-tailed" || resumed.GetStartTime() != nil {
		t.Fatalf("reconnect params = %v, want the last cursor", resumed)
	}
}

const (
	proxyTailLookback = 2 * time.Second
	streamWait        = 5 * time.Second
)

type windowProxy struct {
	observabilityv1connect.UnimplementedObservabilityServiceHandler

	now      time.Time
	backfill []*observabilityv1.LogEntry
	live     []*observabilityv1.LogEntry
}

func (p *windowProxy) QueryLogs(
	_ context.Context,
	_ *observabilityv1.QueryLogsRequest,
) (*observabilityv1.QueryLogsResponse, error) {
	return &observabilityv1.QueryLogsResponse{Entries: p.backfill}, nil
}

func (p *windowProxy) TailLogs(
	ctx context.Context,
	req *observabilityv1.TailLogsRequest,
	stream observabilityv1connect.ObservabilityServiceTailLogsServerStream,
) error {
	after := p.now.Add(-proxyTailLookback)
	if start := req.GetParams().GetStartTime(); start != nil {
		after = start.AsTime()
	}
	batch := &observabilityv1.TailLogsResponse{}
	for _, e := range p.live {
		if e.GetTimestamp().AsTime().After(after) {
			batch.Entries = append(batch.Entries, e)
		}
	}
	if err := stream.Send(batch); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

func streamUntil(t *testing.T, proxy *windowProxy, window Window, want int) []*observabilityv1.LogEntry {
	t.Helper()
	client := newClient(proxy)
	ctx, cancel := context.WithTimeout(t.Context(), streamWait)
	defer cancel()
	var mu sync.Mutex
	var got []*observabilityv1.LogEntry
	emit := func(e *observabilityv1.LogEntry) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, e)
		if len(got) == want {
			cancel()
		}
		return nil
	}
	if err := client.Stream(ctx, Filter{Scope: &observabilityv1.Scope{WorkspaceId: "ws"}}, window, emit); err != nil {
		t.Fatalf("stream: %v", err)
	}
	return got
}

func bodies(entries []*observabilityv1.LogEntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.GetBody())
	}
	return out
}

func TestFollowTailsFromTheEndOfTheBackfill(t *testing.T) {
	proxy := &windowProxy{
		now:      base.Add(6 * time.Second),
		backfill: []*observabilityv1.LogEntry{entry(1, "backfilled")},
		live:     []*observabilityv1.LogEntry{entry(1, "backfilled"), entry(3, "in the gap"), entry(5, "tailed")},
	}
	window := Window{Start: base, End: base.Add(time.Second), Follow: true}
	got := bodies(streamUntil(t, proxy, window, 3))
	if want := []string{"backfilled", "in the gap", "tailed"}; !slices.Equal(got, want) {
		t.Fatalf("entries = %v, want %v", got, want)
	}
}

func podEntry(second int, pod, body string) *observabilityv1.LogEntry {
	e := entry(second, body)
	e.ResourceAttributes = map[string]string{"loco.replica": pod}
	return e
}

func TestTailKeepsTheSameLineFromTwoPods(t *testing.T) {
	first := podEntry(3, "app-a", "GET /health 200")
	second := podEntry(3, "app-b", "GET /health 200")
	proxy := &windowProxy{
		now:  base.Add(4 * time.Second),
		live: []*observabilityv1.LogEntry{first, second},
	}
	window := Window{Start: base, End: base.Add(time.Second), Follow: true}
	got := streamUntil(t, proxy, window, 2)
	if len(got) != 2 {
		t.Fatalf("got %d entries, want 2", len(got))
	}
	pods := []string{got[0].GetResourceAttributes()["loco.replica"], got[1].GetResourceAttributes()["loco.replica"]}
	if want := []string{"app-a", "app-b"}; !slices.Equal(pods, want) {
		t.Fatalf("pods = %v, want %v", pods, want)
	}
}

func TestBackfillKeepsTheNewestOfTiedLines(t *testing.T) {
	const newest = "new"
	old, newer := entry(5, "old"), entry(5, newest)
	proxy := &fakeProxy{entries: []*observabilityv1.LogEntry{entry(1, "before"), old, newer}, pageSize: 1}
	client := newClient(proxy)
	filter := BuildFilter("ws", "build-1")
	for limit, want := range map[int32][]string{1: {newest}, 2: {"old", newest}, 0: {"before", "old", newest}} {
		var got []string
		if err := client.Backfill(t.Context(), filter, base, base.Add(time.Hour), limit, collect(&got)); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("limit %d: entries = %v, want %v", limit, got, want)
		}
	}
}

// resettingServer resets its first tail before a line and its second after one.
type resettingServer struct {
	observabilityv1connect.UnimplementedObservabilityServiceHandler

	cursors []string
	done    context.CancelFunc
}

func (s *resettingServer) TailLogs(
	_ context.Context,
	req *observabilityv1.TailLogsRequest,
	stream observabilityv1connect.ObservabilityServiceTailLogsServerStream,
) error {
	s.cursors = append(s.cursors, req.GetParams().GetCursor())
	switch len(s.cursors) {
	case 1:
		panic(http.ErrAbortHandler)
	case 2:
		if err := stream.Send(&observabilityv1.TailLogsResponse{
			Entries: []*observabilityv1.LogEntry{entry(1, "backfilled"), entry(5, "a")}, Cursor: "after-a",
		}); err != nil {
			return err
		}
		panic(http.ErrAbortHandler)
	default:
		s.done()
		return nil
	}
}

func TestTailResumesAfterStreamReset(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	service := &resettingServer{done: cancel}
	server := connect.NewServer()
	observabilityv1connect.RegisterObservabilityServiceHandler(server, service)
	client := &Client{Observability: rpc.NewClients(rpctest.HTTP2Client(t, server)).Observability}

	var got []string
	if err := client.Tail(ctx, Filter{}, base.Add(time.Second), collect(&got)); err != nil {
		t.Fatalf("tail: %v", err)
	}
	if want := []string{"a"}; !slices.Equal(got, want) {
		t.Fatalf("lines = %v, want %v", got, want)
	}
	if want := []string{"", "", "after-a"}; !slices.Equal(service.cursors, want) {
		t.Fatalf("cursors = %q, want %q", service.cursors, want)
	}
}

// steadyServer sends one line on each tail and keeps the stream open.
type steadyServer struct {
	observabilityv1connect.UnimplementedObservabilityServiceHandler
}

func (steadyServer) TailLogs(
	ctx context.Context,
	_ *observabilityv1.TailLogsRequest,
	stream observabilityv1connect.ObservabilityServiceTailLogsServerStream,
) error {
	if err := stream.Send(&observabilityv1.TailLogsResponse{
		Entries: []*observabilityv1.LogEntry{entry(5, "a")},
	}); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

func TestTailEndsWhenEmitFails(t *testing.T) {
	server := connect.NewServer()
	observabilityv1connect.RegisterObservabilityServiceHandler(server, steadyServer{})
	client := &Client{Observability: rpc.NewClients(rpctest.HTTP2Client(t, server)).Observability}
	lookup := connect.NewError(connect.CodeUnavailable, "get resource")
	calls := 0

	err := client.Tail(t.Context(), Filter{}, base, func(*observabilityv1.LogEntry) error {
		if calls++; calls > 1 {
			return errors.New("the line was emitted twice")
		}
		return lookup
	})

	if !errors.Is(err, lookup) {
		t.Fatalf("tail error = %v, want %v", err, lookup)
	}
}

package traces

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	defaultTraceLimit  = 20
	maxTraceLimit      = 200
	defaultTraceWindow = time.Hour
	// pollInterval is how often --follow asks for new traces.
	pollInterval = 3 * time.Second
	// traceLateness is how far before the newest printed trace --follow looks again, for traces
	// the API stores a little after they start.
	traceLateness = 30 * time.Second
	timeLayout    = time.RFC3339
)

// BuildTracesCmd returns `loco traces`.
func BuildTracesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "traces",
		Short: "List and inspect request traces",
		Long:  "Commands for the traces the workspace's services and jobs send.",
	}
	cmd.AddCommand(newListCmd(), newGetCmd())
	return cmd
}

func newListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list [name...]",
		Short: "List recent traces, newest first",
		Long: `List recent traces from every service and job in the workspace, or from the named ones,
newest first. With --follow, list them oldest first and keep printing new traces as they arrive.

Examples:
  loco traces list
  loco traces list api --since 6h --limit 50
  loco traces list --query 'status:error'
  loco traces list api worker --follow --output json`,
		Args: cobra.ArbitraryArgs,
		RunE: runList,
	}
	addScopeFlags(cmd)
	cmd.Flags().BoolP("follow", "f", false, "Keep printing new traces")
	cmd.Flags().Duration("since", defaultTraceWindow, "How far back to look")
	cmd.Flags().StringP("query", "q", "", "Only traces matching this query, such as 'status:error checkout'")
	cmd.Flags().Int32P("limit", "n", defaultTraceLimit, "Number of traces to show, up to 200")
	return cmd
}

func newGetCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "get <trace-id>",
		Short: "Show a trace's spans",
		Long: `Show a trace's spans as a tree, each with its resource, duration and status.

Examples:
  loco traces get 4bf92f3577b34da6a3ce929d0e0e4736
  loco traces get 4bf92f3577b34da6a3ce929d0e0e4736 --output json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runGet(cmd, args[0])
		},
	}
	addScopeFlags(cmd)
	return cmd
}

func addScopeFlags(cmd *cobra.Command) {
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddEnvironmentFilterFlag(cmd)
	cmdutil.AddOutputFlag(cmd)
}

// scope is the workspace, environment and resources a command reads traces from.
type scope struct {
	target    cmdutil.Target
	resources []*resourcev1.Resource
}

func resolveScope(ctx context.Context, cmd *cobra.Command, names []string) (scope, error) {
	t, err := cmdutil.ResolveTarget(ctx, cmd)
	if err != nil {
		return scope{}, err
	}
	if t, err = t.WithNamedEnvironment(ctx, cmd); err != nil {
		return scope{}, err
	}
	s := scope{target: t}
	for _, name := range names {
		resource, serviceErr := t.Service(ctx, name)
		if serviceErr != nil {
			return scope{}, serviceErr
		}
		s.resources = append(s.resources, resource)
	}
	return s, nil
}

func (s scope) proto() *observabilityv1.Scope {
	ids := make([]string, 0, len(s.resources))
	for _, resource := range s.resources {
		ids = append(ids, resource.GetId())
	}
	return &observabilityv1.Scope{
		WorkspaceId:   s.target.WorkspaceID,
		EnvironmentId: s.target.Environment.GetId(),
		ResourceIds:   ids,
	}
}

type listOptions struct {
	json   bool
	follow bool
	since  time.Duration
	query  string
	limit  int32
}

func readListOptions(cmd *cobra.Command) (listOptions, error) {
	var opts listOptions
	var err error
	if opts.json, err = cmdutil.JSONOutput(cmd); err != nil {
		return opts, err
	}
	if opts.follow, err = cmd.Flags().GetBool("follow"); err != nil {
		return opts, fmt.Errorf("error reading follow flag: %w", err)
	}
	if opts.since, err = cmd.Flags().GetDuration("since"); err != nil {
		return opts, fmt.Errorf("error reading since flag: %w", err)
	}
	if opts.query, err = cmd.Flags().GetString("query"); err != nil {
		return opts, fmt.Errorf("error reading query flag: %w", err)
	}
	if opts.limit, err = cmd.Flags().GetInt32("limit"); err != nil {
		return opts, fmt.Errorf("error reading limit flag: %w", err)
	}
	if opts.limit < 1 || opts.limit > maxTraceLimit {
		return opts, errors.New("--limit must be between 1 and 200")
	}
	if opts.since <= 0 {
		return opts, errors.New("--since must be positive")
	}
	return opts, nil
}

func runList(cmd *cobra.Command, names []string) error {
	opts, err := readListOptions(cmd)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
	defer stop()
	s, err := resolveScope(ctx, cmd, names)
	if err != nil {
		return err
	}

	end := time.Now()
	resp, err := s.target.Clients.Observability.ListTraces(ctx, &observabilityv1.ListTracesRequest{
		Scope: s.proto(),
		Params: &observabilityv1.ListTracesParams{
			StartTime: timestamppb.New(end.Add(-opts.since)),
			EndTime:   timestamppb.New(end),
			Query:     opts.query,
			PageSize:  opts.limit,
		},
	})
	if err != nil {
		return fmt.Errorf("list traces: %w", err)
	}
	summaries := resp.GetSummaries()
	out := cmd.OutOrStdout()
	printer := &tracePrinter{out: out, json: opts.json, names: s.target.ResourceNames(s.resources)}
	if !opts.follow {
		if opts.json {
			return cmdutil.WriteJSON(out, &observabilityv1.ListTracesResponse{Summaries: summaries})
		}
		if len(summaries) == 0 {
			_, err = fmt.Fprintf(out, "No traces in the last %s.\n", opts.since)
			return err
		}
		return printer.print(ctx, summaries)
	}

	slices.Reverse(summaries)
	f := newFollower(s, opts.query, end)
	f.record(summaries)
	if err = printer.print(ctx, summaries); err != nil {
		return err
	}
	err = f.follow(ctx, printer.print)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// tracePrinter prints summaries as JSON lines or as table rows under one header.
type tracePrinter struct {
	out     io.Writer
	json    bool
	names   *cmdutil.ResourceNames
	printed bool
}

func (p *tracePrinter) print(ctx context.Context, summaries []*observabilityv1.TraceSummary) error {
	if p.json {
		for _, summary := range summaries {
			if err := cmdutil.WriteJSON(p.out, summary); err != nil {
				return err
			}
		}
		return nil
	}
	w := tabwriter.NewWriter(p.out, 0, 4, 2, ' ', 0)
	if !p.printed {
		fmt.Fprintln(w, "TRACE ID\tSTART\tROOT SPAN\tRESOURCE\tDURATION\tSTATUS")
		p.printed = true
	}
	for _, summary := range summaries {
		resource, err := p.names.Slug(ctx, summary.GetResourceId())
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n",
			summary.GetTraceId(),
			summary.GetStartTime().AsTime().UTC().Format(timeLayout),
			orDash(summary.GetRootSpanName()),
			resource,
			formatDuration(summary.GetDurationNanos()),
			traceStatus(summary.GetStatus()),
		)
	}
	return w.Flush()
}

// follower polls ListTraces for traces that started after the newest one printed, remembering
// the IDs it printed within traceLateness of it so none prints twice.
type follower struct {
	scope  scope
	query  string
	latest time.Time
	seen   map[string]time.Time
}

func newFollower(s scope, query string, since time.Time) *follower {
	return &follower{scope: s, query: query, latest: since, seen: map[string]time.Time{}}
}

func (f *follower) follow(
	ctx context.Context,
	emit func(context.Context, []*observabilityv1.TraceSummary) error,
) error {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		fresh, err := f.poll(ctx)
		if err != nil {
			return err
		}
		if err := emit(ctx, fresh); err != nil {
			return err
		}
	}
}

// poll returns the traces not yet printed, oldest first.
func (f *follower) poll(ctx context.Context) ([]*observabilityv1.TraceSummary, error) {
	params := &observabilityv1.ListTracesParams{
		StartTime: timestamppb.New(f.latest.Add(-traceLateness)),
		EndTime:   timestamppb.Now(),
		Query:     f.query,
		PageSize:  maxTraceLimit,
		OrderBy:   observabilityv1.TraceOrder_TRACE_ORDER_START_TIME,
	}
	var fresh []*observabilityv1.TraceSummary
	for {
		req := &observabilityv1.ListTracesRequest{Scope: f.scope.proto(), Params: params}
		resp, err := f.scope.target.Clients.Observability.ListTraces(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("list traces: %w", err)
		}
		for _, summary := range resp.GetSummaries() {
			if _, ok := f.seen[summary.GetTraceId()]; !ok {
				fresh = append(fresh, summary)
			}
		}
		if resp.GetNextPageToken() == "" {
			break
		}
		params.PageToken = resp.GetNextPageToken()
	}
	f.record(fresh)
	return fresh, nil
}

func (f *follower) record(summaries []*observabilityv1.TraceSummary) {
	for _, summary := range summaries {
		start := summary.GetStartTime().AsTime()
		f.seen[summary.GetTraceId()] = start
		if start.After(f.latest) {
			f.latest = start
		}
	}
	horizon := f.latest.Add(-traceLateness)
	for id, start := range f.seen {
		if start.Before(horizon) {
			delete(f.seen, id)
		}
	}
}

func runGet(cmd *cobra.Command, traceID string) error {
	asJSON, err := cmdutil.JSONOutput(cmd)
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	s, err := resolveScope(ctx, cmd, nil)
	if err != nil {
		return err
	}
	resp, err := s.target.Clients.Observability.GetTrace(ctx, &observabilityv1.GetTraceRequest{
		Scope:  s.proto(),
		Params: &observabilityv1.GetTraceParams{TraceId: strings.ToLower(traceID)},
	})
	if err != nil {
		return fmt.Errorf("get trace %s: %w", traceID, err)
	}
	out := cmd.OutOrStdout()
	if asJSON {
		return cmdutil.WriteJSON(out, resp)
	}
	if len(resp.GetSpans()) == 0 {
		return fmt.Errorf("trace %s has no spans in this workspace", traceID)
	}
	names := s.target.ResourceNames(nil)
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "SPAN\tRESOURCE\tDURATION\tSTATUS")
	for _, row := range spanTree(resp.GetSpans()) {
		resource, err := names.Slug(ctx, row.span.GetResourceId())
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "%s%s\t%s\t%s\t%s\n",
			strings.Repeat("  ", row.depth),
			orDash(row.span.GetName()),
			resource,
			formatDuration(row.span.GetDurationNanos()),
			spanStatus(row.span.GetStatusCode()),
		)
	}
	return w.Flush()
}

type spanRow struct {
	span  *observabilityv1.TraceSpan
	depth int
}

// spanTree orders spans depth first, each child under its parent by start time. A span whose
// parent is missing from the trace is a root.
func spanTree(spans []*observabilityv1.TraceSpan) []spanRow {
	ids := make(map[string]bool, len(spans))
	for _, span := range spans {
		ids[span.GetSpanId()] = true
	}
	children := map[string][]*observabilityv1.TraceSpan{}
	var roots []*observabilityv1.TraceSpan
	for _, span := range spans {
		parent := span.GetParentSpanId()
		if parent == "" || !ids[parent] {
			roots = append(roots, span)
			continue
		}
		children[parent] = append(children[parent], span)
	}
	rows := make([]spanRow, 0, len(spans))
	var walk func(level []*observabilityv1.TraceSpan, depth int)
	walk = func(level []*observabilityv1.TraceSpan, depth int) {
		slices.SortStableFunc(level, func(a, b *observabilityv1.TraceSpan) int {
			return a.GetStartTime().AsTime().Compare(b.GetStartTime().AsTime())
		})
		for _, span := range level {
			rows = append(rows, spanRow{span: span, depth: depth})
			walk(children[span.GetSpanId()], depth+1)
		}
	}
	walk(roots, 0)
	return rows
}

func formatDuration(nanos uint64) string {
	d := time.Duration(nanos)
	if d < time.Second {
		return d.Round(10 * time.Microsecond).String()
	}
	return d.Round(time.Millisecond).String()
}

func traceStatus(status observabilityv1.TraceStatus) string {
	switch status {
	case observabilityv1.TraceStatus_TRACE_STATUS_OK:
		return "OK"
	case observabilityv1.TraceStatus_TRACE_STATUS_ERROR:
		return "Error"
	default:
		return "Unset"
	}
}

// spanStatus reads the OpenTelemetry status code a span stores as a name or a number.
func spanStatus(code string) string {
	switch strings.ToLower(code) {
	case "ok", "status_code_ok", "1":
		return "OK"
	case "error", "status_code_error", "2":
		return "Error"
	default:
		return "Unset"
	}
}

func orDash(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

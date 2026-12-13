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

	"connectrpc.com/connect/v2"
	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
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
	// settleDelay is how long --follow waits after a trace starts before printing it. ListTraces
	// summarizes the spans stored so far, and a trace's root span ends, and is stored, last.
	settleDelay = 5 * time.Second
	timeLayout  = time.RFC3339
)

// BuildTracesCmd returns `loco trace`.
func BuildTracesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "trace",
		Aliases: []string{"traces"},
		Short:   "List and inspect request traces",
		Long:    "Commands for the traces the workspace's services and jobs send.",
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
  loco trace list
  loco trace list api --since 6h --limit 50
  loco trace list --query 'status:error'
  loco trace list api worker --follow --output json`,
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
  loco trace get 4bf92f3577b34da6a3ce929d0e0e4736
  loco trace get 4bf92f3577b34da6a3ce929d0e0e4736 --output json`,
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
	cmdutil.AddEnvironmentFlag(cmd)
	cmdutil.AddOutputFlag(cmd)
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
	opts.json = cmdutil.JSONOutput(cmd)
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
	s, err := cmdutil.ResolveTelemetryScope(ctx, cmd, names)
	if err != nil {
		return err
	}

	end := time.Now()
	resp, err := s.Clients.Observability.ListTraces(ctx, &observabilityv1.ListTracesRequest{
		Scope: s.Scope,
		Params: &observabilityv1.ListTracesParams{
			StartTime: timestamppb.New(end.Add(-opts.since)),
			EndTime:   timestamppb.New(end),
			Query:     opts.query,
			PageSize:  opts.limit,
		},
	})
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("list traces: %w", err)
	}
	summaries := resp.GetSummaries()
	out := cmd.OutOrStdout()
	printer := &tracePrinter{out: out, json: opts.json, names: s.ResourceNames(s.Resources)}
	if !opts.follow {
		if opts.json {
			return cmdutil.WriteJSON(out, resp)
		}
		if len(summaries) == 0 {
			_, err = fmt.Fprintf(out, "No traces in the last %s.\n", opts.since)
			return err
		}
		return printer.print(ctx, summaries)
	}

	f := &follower{scope: s, query: opts.query, floor: end.Add(-opts.since), latest: end, seen: map[string]time.Time{}}
	if resp.GetNextPageToken() != "" && len(summaries) > 0 {
		// Older traces than the page shows stay unshown, so new rows keep their order.
		f.floor = summaries[len(summaries)-1].GetStartTime().AsTime()
	}
	err = f.follow(ctx, printer, summaries)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// tracePrinter prints summaries as JSON lines or as table rows under one header, which comes with
// the first rows.
type tracePrinter struct {
	out     io.Writer
	json    bool
	names   *cmdutil.ResourceNames
	printed bool
}

func (p *tracePrinter) print(ctx context.Context, summaries []*observabilityv1.TraceSummary) error {
	if len(summaries) == 0 {
		return nil
	}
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
	scope cmdutil.TelemetryScope
	query string
	// floor is the earliest start a poll asks for: --since, or the oldest trace of a full first page.
	floor  time.Time
	latest time.Time
	seen   map[string]time.Time
}

// follow prints first, then every new trace, until ctx ends. A poll the API could not answer is
// tried again on the next tick.
func (f *follower) follow(ctx context.Context, p *tracePrinter, first []*observabilityv1.TraceSummary) error {
	if err := f.print(ctx, p, first, time.Now()); err != nil {
		return err
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		batch, err := f.poll(ctx)
		switch connect.CodeOf(err) {
		case connect.CodeUnavailable, connect.CodeDeadlineExceeded:
			continue
		}
		if err != nil {
			return err
		}
		if err := f.print(ctx, p, batch, time.Now()); err != nil {
			return err
		}
	}
}

// print prints the traces of batch not printed yet that started settleDelay before now, oldest first.
func (f *follower) print(
	ctx context.Context,
	p *tracePrinter,
	batch []*observabilityv1.TraceSummary,
	now time.Time,
) error {
	settled := now.Add(-settleDelay)
	var fresh []*observabilityv1.TraceSummary
	for _, summary := range batch {
		_, seen := f.seen[summary.GetTraceId()]
		if !seen && summary.GetStartTime().AsTime().Before(settled) {
			fresh = append(fresh, summary)
		}
	}
	slices.SortStableFunc(fresh, func(a, b *observabilityv1.TraceSummary) int {
		return a.GetStartTime().AsTime().Compare(b.GetStartTime().AsTime())
	})
	f.record(fresh)
	return p.print(ctx, fresh)
}

// poll lists the traces that started from traceLateness before the newest one printed.
func (f *follower) poll(ctx context.Context) ([]*observabilityv1.TraceSummary, error) {
	params := &observabilityv1.ListTracesParams{
		StartTime: timestamppb.New(later(f.latest.Add(-traceLateness), f.floor)),
		EndTime:   timestamppb.Now(),
		Query:     f.query,
		PageSize:  maxTraceLimit,
		OrderBy:   observabilityv1.TraceOrder_TRACE_ORDER_START_TIME,
	}
	var batch []*observabilityv1.TraceSummary
	for {
		req := &observabilityv1.ListTracesRequest{Scope: f.scope.Scope, Params: params}
		resp, err := f.scope.Clients.Observability.ListTraces(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("list traces: %w", err)
		}
		batch = append(batch, resp.GetSummaries()...)
		if resp.GetNextPageToken() == "" {
			return batch, nil
		}
		params.PageToken = resp.GetNextPageToken()
	}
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
	asJSON := cmdutil.JSONOutput(cmd)
	ctx := cmd.Context()
	s, err := cmdutil.ResolveTelemetryScope(ctx, cmd, nil)
	if err != nil {
		return err
	}
	resp, err := s.Clients.Observability.GetTrace(ctx, &observabilityv1.GetTraceRequest{
		Scope:  s.Scope,
		Params: &observabilityv1.GetTraceParams{TraceId: strings.ToLower(traceID)},
	})
	if err != nil {
		return fmt.Errorf("get trace %s: %w", traceID, err)
	}
	if len(resp.GetSpans()) == 0 {
		return fmt.Errorf("trace %s has no spans in this environment", traceID)
	}
	out := cmd.OutOrStdout()
	if asJSON {
		return cmdutil.WriteJSON(out, resp)
	}
	names := s.ResourceNames(nil)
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
	unique := make([]*observabilityv1.TraceSpan, 0, len(spans))
	ids := make(map[string]bool, len(spans))
	for _, span := range spans {
		// An exporter that retries a batch stores its spans twice.
		if !ids[span.GetSpanId()] {
			ids[span.GetSpanId()] = true
			unique = append(unique, span)
		}
	}
	children := map[string][]*observabilityv1.TraceSpan{}
	var roots []*observabilityv1.TraceSpan
	for _, span := range unique {
		parent := span.GetParentSpanId()
		if parent == "" || !ids[parent] {
			roots = append(roots, span)
			continue
		}
		children[parent] = append(children[parent], span)
	}
	rows := make([]spanRow, 0, len(unique))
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

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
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

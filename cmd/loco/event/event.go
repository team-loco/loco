// Package event lists and follows the events Loco records about a workspace's resources.
package event

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"time"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
	"github.com/team-loco/loco/gen/go/loco/event/v1/eventv1connect"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
	"github.com/team-loco/loco/internal/rpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	// checkInterval is how long --follow waits between checks for new events.
	checkInterval = 5 * time.Second
	// checkPageSize is the most events one request of a check returns, the API's maximum.
	checkPageSize = 500
	// maxCheckReads is the most requests one check makes back to back while the API has more.
	maxCheckReads = 10
)

// maxNames is the most resource IDs ListEventsRequest.resource_ids holds.
const maxNames = 100

var (
	errNegativeLimit = errors.New("--limit must not be negative")
	errNegativeSince = errors.New("--since must not be negative")
	errTooManyNames  = fmt.Errorf("name at most %d resources", maxNames)
)

// BuildEventCmd returns the "event" group.
func BuildEventCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "event",
		Aliases: []string{"events"},
		Short:   "Show the events of a workspace's resources",
		Long:    "Commands for the events Loco records about the resources of a workspace's environment.",
	}
	cmd.AddCommand(newCmd(&cobra.Command{
		Use:   "list [name...]",
		Short: "List the events of every resource, or of the named ones",
		Long: `List the events of every resource in the workspace's environment, oldest first.
With names, list only those resources' events.

With --follow, keep printing new events as they happen until Ctrl-C. With --output json,
the list prints one ListEventsResponse, newest first, and --follow prints one event per line,
oldest first.

Examples:
  loco event list
  loco event list web worker --limit 20
  loco event list --since 1h --type deployment.failed --type build.failed
  loco event list --follow
  loco event list --output json`,
		Args: cobra.ArbitraryArgs,
	}))
	return cmd
}

// NewResourceEventsCmd returns "resource events", the events of one resource.
func NewResourceEventsCmd() *cobra.Command {
	return newCmd(&cobra.Command{
		Use:   "events <name>",
		Short: "Show service events",
		Long: `Display Loco events for a service, oldest first.

With --follow, keep printing new events as they happen until Ctrl-C. With --output json,
the list prints one ListEventsResponse, newest first, and --follow prints one event per line,
oldest first.

Examples:
  loco resource events myapp
  loco resource events myapp --limit 20
  loco resource events myapp --follow
  loco resource events myapp --type deployment.failed --type build.failed
  loco resource events myapp --request 7f1c0a3e-2b44-4c8e-9a51-6d0e8b2f4c19
  loco resource events myapp --output json`,
		Args: cobra.ExactArgs(1),
	})
}

func newCmd(cmd *cobra.Command) *cobra.Command {
	cmd.RunE = run
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddEnvironmentFlag(cmd)
	cmdutil.AddOutputFlag(cmd)
	cmd.Flags().BoolP(
		"follow", "f", false, "Keep printing new events as they happen; with -o json, one event per line, oldest first",
	)
	cmd.Flags().Int32P("limit", "n", 0, "Number of recent events to show (0 = all)")
	cmd.Flags().Duration("since", 0, "Only events from this far back, such as 1h (0 = no limit)")
	cmd.Flags().String("request", "", "Only events caused by this request ID")
	cmd.Flags().StringArray("type", nil, "Only events of this type, such as deployment.failed; repeat for more")
	return cmd
}

type options struct {
	follow bool
	json   bool
	limit  int32
	since  time.Duration
	filter *eventv1.EventFilter
}

func readOptions(cmd *cobra.Command) (options, error) {
	opts := options{json: cmdutil.JSONOutput(cmd)}
	var err error
	flags := cmd.Flags()
	if opts.follow, err = flags.GetBool("follow"); err != nil {
		return opts, fmt.Errorf("error reading follow flag: %w", err)
	}
	if opts.limit, err = flags.GetInt32("limit"); err != nil {
		return opts, fmt.Errorf("error reading limit flag: %w", err)
	}
	if opts.since, err = flags.GetDuration("since"); err != nil {
		return opts, fmt.Errorf("error reading since flag: %w", err)
	}
	opts.filter = &eventv1.EventFilter{}
	if opts.filter.Types, err = flags.GetStringArray("type"); err != nil {
		return opts, fmt.Errorf("error reading type flag: %w", err)
	}
	if opts.filter.RequestId, err = flags.GetString("request"); err != nil {
		return opts, fmt.Errorf("error reading request flag: %w", err)
	}
	if opts.limit < 0 {
		return opts, errNegativeLimit
	}
	if opts.since < 0 {
		return opts, errNegativeSince
	}
	return opts, nil
}

func run(cmd *cobra.Command, names []string) error {
	if len(names) > maxNames {
		return errTooManyNames
	}
	opts, err := readOptions(cmd)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
	defer stop()
	err = show(ctx, cmd, names, opts)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// show prints the events of the named resources, or of every resource, as opts asks.
func show(ctx context.Context, cmd *cobra.Command, names []string, opts options) error {
	t, err := cmdutil.ResolveTarget(ctx, cmd)
	if err != nil {
		return err
	}
	if t, err = t.WithEnvironment(ctx, cmd, false); err != nil {
		return err
	}
	workspace, err := t.Clients.Workspace.GetWorkspace(
		ctx,
		&workspacev1.GetWorkspaceRequest{WorkspaceId: t.WorkspaceID},
	)
	if err != nil {
		return fmt.Errorf("get workspace: %w", err)
	}
	resourceIDs := make([]string, 0, len(names))
	for _, name := range names {
		resource, serviceErr := t.Service(ctx, name)
		if serviceErr != nil {
			return serviceErr
		}
		resourceIDs = append(resourceIDs, resource.GetId())
	}
	var start *timestamppb.Timestamp
	if opts.since > 0 {
		start = timestamppb.New(time.Now().Add(-opts.since))
	}
	list := &eventv1.ListEventsRequest{
		OrgId:             workspace.GetWorkspace().GetOrgId(),
		WorkspaceId:       t.WorkspaceID,
		EnvironmentId:     t.Environment.GetId(),
		ResourceIds:       resourceIDs,
		ReadableResources: true,
		StartTime:         start,
		Filter:            opts.filter,
		// The first page's cursor is read before any page, so a check from it skips no event.
		IncludeFollowCursor: opts.follow,
	}
	history, cursor, err := listEvents(ctx, t.Clients.Event, list, opts.limit)
	if err != nil {
		return err
	}

	out := &printer{out: cmd.OutOrStdout(), json: opts.json, named: len(names) != 1}
	if !opts.follow {
		return out.list(history)
	}
	return followAfter(ctx, t.Clients.Event, list, history, cursor, out)
}

// listEvents returns up to limit of the newest events, newest first, and the first page's follow cursor.
func listEvents(
	ctx context.Context,
	client eventv1connect.EventServiceClient,
	req *eventv1.ListEventsRequest,
	limit int32,
) ([]*eventv1.Event, string, error) {
	var events []*eventv1.Event
	cursor := ""
	req = proto.CloneOf(req)
	for {
		resp, err := client.ListEvents(ctx, req)
		if err != nil {
			return nil, "", fmt.Errorf("list events: %w", err)
		}
		if cursor == "" {
			cursor = resp.GetFollowCursor()
		}
		events = append(events, resp.GetEvents()...)
		limitReached := limit > 0 && len(events) >= int(limit)
		if resp.GetNextPageToken() == "" || limitReached {
			break
		}
		req.PageToken, req.IncludeFollowCursor = resp.GetNextPageToken(), false
	}
	if limit > 0 {
		events = events[:min(len(events), int(limit))]
	}
	return events, cursor, nil
}

// followAfter prints history, newest first, in the order it happened, then the events list selects that the API
// saved after cursor.
func followAfter(
	ctx context.Context,
	client eventv1connect.EventServiceClient,
	list *eventv1.ListEventsRequest,
	history []*eventv1.Event,
	cursor string,
	out *printer,
) error {
	f := &follower{client: client, list: list, out: out}
	if err := f.restart(history, cursor); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(checkInterval):
		}
		if err := rpc.UnlessDropped(f.check(ctx)); err != nil {
			return fmt.Errorf("check for new events: %w", err)
		}
	}
}

// follower prints the events list selects as the API saves them.
type follower struct {
	client eventv1connect.EventServiceClient
	list   *eventv1.ListEventsRequest
	cursor string
	// listed holds the IDs of listed events no check has returned; each is dropped when its event arrives.
	listed map[string]bool
	// newest is when the newest printed event happened.
	newest time.Time
	out    *printer
}

// check prints the events saved since the cursor, moving it past each page it prints.
func (f *follower) check(ctx context.Context) error {
	for range maxCheckReads {
		req := proto.CloneOf(f.list)
		req.FollowCursor, req.PageSize = f.cursor, checkPageSize
		resp, err := f.client.ListEvents(ctx, req)
		if err != nil {
			return err
		}
		if resp.GetReload() {
			return f.reload(ctx)
		}
		fresh := slices.DeleteFunc(resp.GetEvents(), func(event *eventv1.Event) bool {
			listed := f.listed[event.GetId()]
			delete(f.listed, event.GetId())
			return listed
		})
		if err := f.print(fresh); err != nil {
			return err
		}
		f.cursor = resp.GetFollowCursor()
		if !resp.GetMore() {
			break
		}
	}
	return nil
}

// reload lists the events after the newest printed one, for when the API no longer knows the cursor.
func (f *follower) reload(ctx context.Context) error {
	list := proto.CloneOf(f.list)
	if !f.newest.IsZero() {
		list.StartTime = timestamppb.New(f.newest.Add(time.Microsecond))
	}
	events, cursor, err := listEvents(ctx, f.client, list, 0)
	if err != nil {
		return err
	}
	return f.restart(events, cursor)
}

// restart prints listed events, newest first, and continues from the cursor they came with.
func (f *follower) restart(events []*eventv1.Event, cursor string) error {
	f.cursor, f.listed = cursor, make(map[string]bool, len(events))
	for _, event := range events {
		f.listed[event.GetId()] = true
	}
	return f.print(events)
}

// print prints events, newest first, in the order they happened.
func (f *follower) print(events []*eventv1.Event) error {
	for _, event := range events {
		if at := event.GetOccurredAt().AsTime(); at.After(f.newest) {
			f.newest = at
		}
	}
	slices.Reverse(events)
	return f.out.print(events)
}

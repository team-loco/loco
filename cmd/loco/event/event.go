// Package event lists and follows the events Loco records about a workspace's resources.
package event

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
	"github.com/team-loco/loco/gen/go/loco/event/v1/eventv1connect"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const reconnectDelay = time.Second

// maxNames is the most resource IDs ListEventsRequest.resource_ids holds.
const maxNames = 100

var (
	errNegativeLimit = errors.New("--limit must not be negative")
	errNegativeSince = errors.New("--since must not be negative")
	errTooManyNames  = fmt.Errorf("name at most %d resources", maxNames)
)

// BuildEventsCmd returns the "event" group.
func BuildEventsCmd() *cobra.Command {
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
	resources := make([]*resourcev1.Resource, 0, len(names))
	resourceIDs := make([]string, 0, len(names))
	for _, name := range names {
		resource, serviceErr := t.Service(ctx, name)
		if serviceErr != nil {
			return serviceErr
		}
		resources = append(resources, resource)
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
	}
	history, cursor, err := listEvents(ctx, t.Clients.Event, list, opts.limit)
	if err != nil {
		return err
	}

	out := &printer{out: cmd.OutOrStdout(), json: opts.json}
	if len(names) != 1 {
		out.resources = t.ResourceNames(resources)
	}
	if !opts.follow {
		return out.list(ctx, history)
	}
	return followAfter(ctx, t.Clients.Event, list, history, cursor, out)
}

// listEvents returns up to limit of the newest events, newest first, and the first page's stream
// cursor: it was captured before any page was read, so streaming from it skips no event.
func listEvents(
	ctx context.Context,
	client eventv1connect.EventServiceClient,
	req *eventv1.ListEventsRequest,
	limit int32,
) ([]*eventv1.Event, string, error) {
	var events []*eventv1.Event
	cursor := ""
	for {
		resp, err := client.ListEvents(ctx, req)
		if err != nil {
			return nil, "", fmt.Errorf("list events: %w", err)
		}
		if cursor == "" {
			cursor = resp.GetStreamCursor()
		}
		events = append(events, resp.GetEvents()...)
		limitReached := limit > 0 && len(events) >= int(limit)
		if resp.GetNextPageToken() == "" || limitReached {
			break
		}
		req.PageToken = resp.GetNextPageToken()
	}
	if limit > 0 {
		events = events[:min(len(events), int(limit))]
	}
	return events, cursor, nil
}

// followAfter prints history oldest first, then follows the events list selects from cursor on.
func followAfter(
	ctx context.Context,
	client eventv1connect.EventServiceClient,
	list *eventv1.ListEventsRequest,
	history []*eventv1.Event,
	cursor string,
	out *printer,
) error {
	seen := make(map[string]bool, len(history))
	for _, event := range history {
		seen[event.GetId()] = true
	}
	slices.Reverse(history)
	if err := out.print(ctx, history); err != nil {
		return err
	}
	s := &stream{client: client, req: streamRequest(list, cursor), seen: seen, out: out}
	return s.follow(ctx)
}

// streamRequest selects the events list selects, from cursor on.
func streamRequest(list *eventv1.ListEventsRequest, cursor string) *eventv1.StreamEventsRequest {
	return &eventv1.StreamEventsRequest{
		Cursor:            cursor,
		OrgId:             list.GetOrgId(),
		WorkspaceId:       list.GetWorkspaceId(),
		EnvironmentId:     list.GetEnvironmentId(),
		ResourceIds:       list.GetResourceIds(),
		ReadableResources: list.GetReadableResources(),
		StartTime:         list.GetStartTime(),
		Filter:            list.GetFilter(),
	}
}

// stream prints the events StreamEvents sends for req, moving req.Cursor past each batch it prints.
type stream struct {
	client eventv1connect.EventServiceClient
	req    *eventv1.StreamEventsRequest
	// seen holds the IDs history printed until the first batch arrives: the stream starts at the
	// cursor captured before history was read, so only that batch can repeat history's events.
	seen map[string]bool
	out  *printer
}

// follow prints events until ctx ends, reconnecting from the last cursor whenever the connection drops.
func (s *stream) follow(ctx context.Context) error {
	for {
		err := s.receive(ctx)
		if !errors.Is(err, io.EOF) && connect.CodeOf(err) != connect.CodeUnavailable {
			return fmt.Errorf("stream events: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(reconnectDelay):
		}
	}
}

// receive reads one connection until it ends.
func (s *stream) receive(ctx context.Context) error {
	conn, err := s.client.StreamEvents(ctx, s.req)
	if err != nil {
		return err
	}
	for {
		msg, err := conn.Receive()
		if err != nil {
			return errors.Join(err, conn.Close())
		}
		fresh := slices.DeleteFunc(msg.GetEvents(), func(event *eventv1.Event) bool {
			return s.seen[event.GetId()]
		})
		s.seen = nil
		if err := s.out.print(ctx, fresh); err != nil {
			return errors.Join(err, conn.Close())
		}
		s.req.Cursor = msg.GetCursor()
	}
}

package resource

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/logstream"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

const (
	outputText       = "text"
	outputJSON       = "json"
	defaultLogLines  = 100
	defaultLogWindow = time.Hour
)

func newLogsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "logs <name>",
		Short: "View service logs",
		Long: `Show a service's logs from every region it runs in, oldest first.

Examples:
  loco resource logs myapp
  loco resource logs myapp --follow
  loco resource logs myapp --since 6h --lines 500 --output json
  loco resource logs myapp --query '@level:error -@path:/healthz'`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runResourceLogs(cmd, args[0])
		},
	}

	cmdutil.AddWorkspaceFlags(cmd)
	cmd.Flags().BoolP("follow", "f", false, "Keep printing new log lines")
	cmd.Flags().Int32P("lines", "n", defaultLogLines, "Number of recent lines to show (0 = every line in --since)")
	cmd.Flags().Duration("since", defaultLogWindow, "How far back to look, up to 24h")
	cmd.Flags().StringP("output", "o", outputText, "Output format (text, json)")
	cmd.Flags().StringP("query", "q", "", "Only lines matching this log query, such as '@level:error timeout'")

	return cmd
}

type logOptions struct {
	query  string
	follow bool
	json   bool
	lines  int32
	since  time.Duration
	emit   logstream.Emit
}

func readLogOptions(cmd *cobra.Command, out io.Writer) (logOptions, error) {
	var opts logOptions
	var err error
	if cmd.Flags().Lookup("query") != nil {
		if opts.query, err = cmd.Flags().GetString("query"); err != nil {
			return opts, err
		}
	}
	if opts.follow, err = cmd.Flags().GetBool("follow"); err != nil {
		return opts, fmt.Errorf("error reading follow flag: %w", err)
	}
	if cmd.Flags().Lookup("lines") != nil {
		if opts.lines, err = cmd.Flags().GetInt32("lines"); err != nil {
			return opts, fmt.Errorf("error reading lines flag: %w", err)
		}
	}
	if cmd.Flags().Lookup("since") != nil {
		if opts.since, err = cmd.Flags().GetDuration("since"); err != nil {
			return opts, fmt.Errorf("error reading since flag: %w", err)
		}
	}
	if opts.lines < 0 {
		return opts, errors.New("--lines must not be negative")
	}
	if opts.since > logstream.MaxRange {
		return opts, errors.New("the API reads logs at most 24h back; lower --since")
	}
	output, err := cmd.Flags().GetString("output")
	if err != nil {
		return opts, fmt.Errorf("error reading output flag: %w", err)
	}
	opts.json = output == outputJSON
	opts.emit, err = logEmitter(out, output)
	return opts, err
}

func logEmitter(out io.Writer, output string) (logstream.Emit, error) {
	switch output {
	case outputJSON:
		return func(entry *observabilityv1.LogEntry) error {
			line, err := protojson.Marshal(entry)
			if err != nil {
				return fmt.Errorf("encode log entry: %w", err)
			}
			_, err = fmt.Fprintln(out, string(line))
			return err
		}, nil
	case outputText:
		return func(entry *observabilityv1.LogEntry) error {
			ts := entry.GetTimestamp().AsTime().UTC().Format(time.RFC3339)
			body := entry.GetBody()
			line := logstream.TrimNewline(body)
			_, err := fmt.Fprintf(out, "%s  %s\n", ts, line)
			return err
		}, nil
	default:
		return nil, fmt.Errorf("invalid output format %q: use text or json", output)
	}
}

func runResourceLogs(cmd *cobra.Command, name string) error {
	opts, err := readLogOptions(cmd, cmd.OutOrStdout())
	if err != nil {
		return err
	}
	parent := cmd.Context()
	ctx, stop := signal.NotifyContext(parent, os.Interrupt)
	defer stop()

	t, err := cmdutil.ResolveTarget(ctx, cmd)
	if err != nil {
		return err
	}
	resourceID, err := logResourceID(ctx, cmd.ErrOrStderr(), t, name)
	if err != nil {
		return err
	}

	filter := logstream.Filter{WorkspaceID: t.WorkspaceID, ResourceIDs: []string{resourceID}, Query: opts.query}
	end := time.Now()
	start := end.Add(-opts.since)
	logs := &logstream.Client{Observability: t.Clients.Observability}
	window := logstream.Window{Start: start, End: end, Limit: opts.lines, Follow: opts.follow}
	streamErr := logs.Stream(ctx, filter, window, opts.emit)
	if ctx.Err() != nil {
		return nil
	}
	return streamErr
}

// logResourceID is the ID of the service called name or, when none exists, of the latest deleted
// resource that had the name.
func logResourceID(ctx context.Context, stderr io.Writer, t cmdutil.Target, name string) (string, error) {
	resource, err := t.Service(ctx, name)
	if err == nil {
		return resource.GetId(), nil
	}
	if connect.CodeOf(err) != connect.CodeNotFound {
		return "", err
	}
	resp, listErr := t.Clients.Observability.ListDeletedResources(
		ctx, &observabilityv1.ListDeletedResourcesRequest{WorkspaceId: t.WorkspaceID},
	)
	if listErr != nil {
		return "", errors.Join(err, listErr)
	}
	for _, deleted := range resp.GetResources() {
		if deleted.GetSlug() == name {
			at := deleted.GetDeletedAt().AsTime().UTC().Format(time.RFC3339)
			if _, printErr := fmt.Fprintf(stderr, "%s was deleted at %s\n", name, at); printErr != nil {
				return "", printErr
			}
			return deleted.GetId(), nil
		}
	}
	return "", err
}

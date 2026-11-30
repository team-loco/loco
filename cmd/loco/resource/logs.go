package resource

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/logstream"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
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
		Short: "View service and cron job logs",
		Long: `Show a service's or cron job's logs from every region it runs in, oldest first.

With --run, show the logs of one run of a cron job, every attempt included, from the time
it started to the time it ended.

Examples:
  loco resource logs myapp
  loco resource logs myapp --follow
  loco resource logs myapp --since 6h --lines 500 --output json
  loco resource logs myapp --query '@level:error -@path:/healthz'
  loco resource logs nightly-backup --run 0199b6c4-5d1e-7f00-8000-000000000001`,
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
	cmd.Flags().String("run", "", "ID of a cron job's run whose logs to show")
	cmd.MarkFlagsMutuallyExclusive("run", "since")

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

// runLogMargin widens a run's window for lines logged just before it was seen starting or after it ended.
const runLogMargin = time.Minute

var errRunNotStarted = errors.New("the run has not started yet, so it has no logs")

// runLogScope selects the pods of one run, named after its Job, over the time the run took.
func runLogScope(run *deploymentv1.CronRun, opts logOptions, now time.Time) (string, logstream.Window, error) {
	if run.GetJobName() == "" {
		return "", logstream.Window{}, errRunNotStarted
	}
	// Job names end in a tick or run ID without a hyphen, so "<job>-" matches only that Job's pods.
	query := "@replica:" + run.GetJobName() + "-*"
	if opts.query != "" {
		query += " (" + opts.query + ")"
	}
	start := run.GetScheduledAt().AsTime()
	if run.GetStartedAt() != nil {
		start = run.GetStartedAt().AsTime()
	}
	window := logstream.Window{Start: start.Add(-runLogMargin), End: now, Limit: opts.lines, Follow: opts.follow}
	if run.GetFinishedAt() != nil {
		window.End = run.GetFinishedAt().AsTime().Add(runLogMargin)
		window.Follow = false
	}
	return query, window, nil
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
	resource, err := t.Service(ctx, name)
	if err != nil {
		return err
	}

	filter := logstream.Filter{WorkspaceID: t.WorkspaceID, ResourceIDs: []string{resource.GetId()}, Query: opts.query}
	end := time.Now()
	window := logstream.Window{Start: end.Add(-opts.since), End: end, Limit: opts.lines, Follow: opts.follow}
	runID, err := cmd.Flags().GetString("run")
	if err != nil {
		return fmt.Errorf("error reading run flag: %w", err)
	}
	if runID != "" {
		run, runErr := getRun(ctx, t, resource, runID)
		if runErr != nil {
			return runErr
		}
		if filter.Query, window, err = runLogScope(run, opts, end); err != nil {
			return err
		}
	}
	logs := &logstream.Client{Observability: t.Clients.Observability}
	streamErr := logs.Stream(ctx, filter, window, opts.emit)
	if ctx.Err() != nil {
		return nil
	}
	return streamErr
}

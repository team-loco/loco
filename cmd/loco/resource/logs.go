package resource

import (
	"context"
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
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const (
	defaultLogLines  = 100
	defaultLogWindow = time.Hour
)

var errRunOfOtherEnvironment = errors.New("run of another environment")

var errRunNeedsOneJob = errors.New("--run takes exactly one job name")

// BuildLogsCmd returns `loco logs`, which reads the logs of a whole workspace or of some of its resources.
func BuildLogsCmd() *cobra.Command {
	long := `Show logs from every service and job in the workspace, or from the named ones,
oldest first. Each line names the resource it came from when more than one is shown.

With --run, show the logs of one run of a job, every attempt included, from the time
it started to the time it ended; --run takes exactly one job name.

Examples:
  loco logs
  loco logs --follow
  loco logs api worker --since 6h --lines 500 --output json
  loco logs --env staging --query 'level:error -path:/healthz'
  loco logs nightly-backup --run 0199b6c4-5d1e-7f00-8000-000000000001`
	return logsCmd("logs [name...]", cobra.ArbitraryArgs, long)
}

func newLogsCmd() *cobra.Command {
	long := `Show a service's or job's logs from every region it runs in, oldest first.

With --run, show the logs of one run of a job, every attempt included, from the time
it started to the time it ended.

Examples:
  loco resource logs myapp
  loco resource logs myapp --follow
  loco resource logs myapp --since 6h --lines 500 --output json
  loco resource logs myapp --query 'level:error -path:/healthz'
  loco resource logs myapp --query '@user.id:42'
  loco resource logs nightly-backup --run 0199b6c4-5d1e-7f00-8000-000000000001`
	return logsCmd("logs <name>", cobra.ExactArgs(1), long)
}

func logsCmd(use string, args cobra.PositionalArgs, long string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   use,
		Short: "View service and job logs",
		Long:  long,
		Args:  args,
		RunE:  runLogs,
	}

	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddEnvironmentFlag(cmd)
	cmdutil.AddOutputFlag(cmd)
	cmd.Flags().BoolP("follow", "f", false, "Keep printing new log lines")
	cmd.Flags().Int32P("lines", "n", defaultLogLines, "Number of recent lines to show (0 = every line in --since)")
	cmd.Flags().Duration("since", defaultLogWindow, "How far back to look, up to 24h")
	cmd.Flags().StringP("query", "q", "",
		"Only lines matching this log query, such as 'level:error timeout'; text matches whole words, ignoring case")
	cmd.Flags().String("run", "", "ID of a job's run whose logs to show")
	cmd.MarkFlagsMutuallyExclusive("run", "since")

	return cmd
}

type logOptions struct {
	query  string
	follow bool
	json   bool
	lines  int32
	since  time.Duration
}

func readLogOptions(cmd *cobra.Command) (logOptions, error) {
	var opts logOptions
	var err error
	opts.json = cmdutil.JSONOutput(cmd)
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
	return opts, nil
}

// logEmitter prints entries as JSON or as text lines, each line led by its resource's name when
// names is set.
func logEmitter(ctx context.Context, out io.Writer, asJSON bool, names *cmdutil.ResourceNames) logstream.Emit {
	if asJSON {
		return func(entry *observabilityv1.LogEntry) error {
			return cmdutil.WriteJSON(out, entry)
		}
	}
	return func(entry *observabilityv1.LogEntry) error {
		ts := entry.GetTimestamp().AsTime().UTC().Format(time.RFC3339)
		line := logstream.TrimNewline(entry.GetBody())
		if names == nil {
			_, err := fmt.Fprintf(out, "%s  %s\n", ts, line)
			return err
		}
		slug, err := names.Slug(ctx, entry.GetResourceId())
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "%s  %s  %s\n", ts, slug, line)
		return err
	}
}

// runLogMargin widens a run's window for lines logged just before it was seen starting or after it ended.
const runLogMargin = time.Minute

var errRunNotStarted = errors.New("the run has not started yet, so it has no logs")

// runLogScope selects the lines of one run over the time the run took.
func runLogScope(run *deploymentv1.JobRun, opts logOptions, now time.Time) (string, logstream.Window, error) {
	if run.GetJobName() == "" {
		return "", logstream.Window{}, errRunNotStarted
	}
	query := "run:" + run.GetId()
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

// resolveRunScope scopes logs to the job and the environment the run belongs to; an environment chosen
// with --env or LOCO_ENV must be that one.
func resolveRunScope(
	ctx context.Context,
	cmd *cobra.Command,
	name, runID string,
) (cmdutil.TelemetryScope, *deploymentv1.JobRun, error) {
	t, err := cmdutil.ResolveTarget(ctx, cmd)
	if err != nil {
		return cmdutil.TelemetryScope{}, nil, err
	}
	job, err := t.Service(ctx, name)
	if err != nil {
		return cmdutil.TelemetryScope{}, nil, err
	}
	run, err := getRun(ctx, t, job, runID)
	if err != nil {
		return cmdutil.TelemetryScope{}, nil, err
	}
	if cmdutil.EnvironmentChosen(cmd) {
		chosen, envErr := t.WithEnvironment(ctx, cmd, false)
		if envErr != nil {
			return cmdutil.TelemetryScope{}, nil, envErr
		}
		if chosen.Environment.GetId() != run.GetEnvironmentId() {
			return cmdutil.TelemetryScope{}, nil, fmt.Errorf(
				"%w: run %s is not in environment %s", errRunOfOtherEnvironment, runID, chosen.Environment.GetSlug(),
			)
		}
	}
	scope := &observabilityv1.Scope{
		WorkspaceId:   t.WorkspaceID,
		EnvironmentId: run.GetEnvironmentId(),
		ResourceIds:   []string{job.GetId()},
	}
	return cmdutil.TelemetryScope{Target: t, Resources: []*resourcev1.Resource{job}, Scope: scope}, run, nil
}

func runLogs(cmd *cobra.Command, names []string) error {
	opts, err := readLogOptions(cmd)
	if err != nil {
		return err
	}
	runID, err := cmd.Flags().GetString("run")
	if err != nil {
		return fmt.Errorf("error reading run flag: %w", err)
	}
	if runID != "" && len(names) != 1 {
		return errRunNeedsOneJob
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
	defer stop()

	var s cmdutil.TelemetryScope
	var run *deploymentv1.JobRun
	if runID == "" {
		s, err = cmdutil.ResolveTelemetryScope(ctx, cmd, names)
	} else {
		s, run, err = resolveRunScope(ctx, cmd, names[0], runID)
	}
	if err != nil {
		return err
	}

	filter := logstream.Filter{Scope: s.Scope, Query: opts.query}
	end := time.Now()
	window := logstream.Window{Start: end.Add(-opts.since), End: end, Limit: opts.lines, Follow: opts.follow}
	if run != nil {
		if filter.Query, window, err = runLogScope(run, opts, end); err != nil {
			return err
		}
	}
	var labels *cmdutil.ResourceNames
	if len(s.Resources) != 1 {
		labels = s.ResourceNames(s.Resources)
	}
	emit := logEmitter(ctx, cmd.OutOrStdout(), opts.json, labels)
	logs := &logstream.Client{Observability: s.Clients.Observability}
	streamErr := logs.Stream(ctx, filter, window, emit)
	if ctx.Err() != nil {
		return nil
	}
	return streamErr
}

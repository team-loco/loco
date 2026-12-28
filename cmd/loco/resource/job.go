package resource

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	outcomePrefix      = "JOB_RUN_OUTCOME_"
	missedReasonPrefix = "JOB_MISSED_REASON_"
	defaultRunsLimit   = 20
	runPollInterval    = 2 * time.Second
	noValue            = "—"
)

var (
	errRunNotSucceeded = errors.New("run did not succeed")
	errRunOfOtherJob   = errors.New("the run belongs to another job")
	errUnknownOutcome  = errors.New("unknown run status")
)

func newRunsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "runs <name> [run-id]",
		Short: "List a job's runs, or show one run with its attempts",
		Long: `List the runs of a job in one environment, newest scheduled first. With a run ID,
show that run and each attempt: a run with retries has one attempt per try.

--env or LOCO_ENV names the environment; a workspace with a single environment uses it.

Examples:
  loco resource runs nightly-backup --env production
  loco resource runs nightly-backup --status failed,timed-out --limit 50
  loco resource runs nightly-backup 0199b6c4-5d1e-7f00-8000-000000000001`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			asJSON := cmdutil.JSONOutput(cmd)
			ctx := cmd.Context()
			t, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			resource, err := t.Job(ctx, args[0])
			if err != nil {
				return err
			}
			if len(args) == 2 {
				run, getErr := getRun(ctx, t, resource, args[1])
				if getErr != nil {
					return getErr
				}
				if asJSON {
					return cmdutil.WriteJSON(cmd.OutOrStdout(), &resourcev1.GetJobRunResponse{Run: run})
				}
				return renderRun(cmd.OutOrStdout(), args[0], run, time.Now())
			}
			req, err := listRunsRequest(cmd)
			if err != nil {
				return err
			}
			if t, err = t.WithEnvironment(ctx, cmd, false); err != nil {
				return err
			}
			req.ResourceId, req.EnvironmentId = resource.GetId(), t.Environment.GetId()
			resp, err := t.Clients.Resource.ListJobRuns(ctx, req)
			if err != nil {
				return fmt.Errorf("list runs of %q: %w", args[0], err)
			}
			if asJSON {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			if len(resp.GetRuns()) == 0 {
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s has no runs in %s.\n", args[0], t.Environment.GetSlug())
				return err
			}
			return printTable(cmd.OutOrStdout(), runHeaders, runRows(resp.GetRuns(), time.Now()))
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddEnvironmentFlag(cmd)
	cmd.Flags().String("region", "", "Only runs in this region")
	cmd.Flags().StringSlice("status", nil, "Only runs with these results: "+strings.Join(runStatuses, ", "))
	cmd.Flags().Int32("limit", defaultRunsLimit, "Most runs to list, up to 200")
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

func listRunsRequest(cmd *cobra.Command) (*resourcev1.ListJobRunsRequest, error) {
	region, err := cmd.Flags().GetString("region")
	if err != nil {
		return nil, fmt.Errorf("error reading region flag: %w", err)
	}
	statuses, err := cmd.Flags().GetStringSlice("status")
	if err != nil {
		return nil, fmt.Errorf("error reading status flag: %w", err)
	}
	limit, err := cmd.Flags().GetInt32("limit")
	if err != nil {
		return nil, fmt.Errorf("error reading limit flag: %w", err)
	}
	req := &resourcev1.ListJobRunsRequest{Region: region, PageSize: limit}
	for _, status := range statuses {
		outcome, err := parseOutcome(status)
		if err != nil {
			return nil, err
		}
		req.Outcomes = append(req.Outcomes, outcome)
	}
	return req, nil
}

// runStatuses are the --status values, one per run outcome.
var runStatuses = outcomeStatuses()

func outcomeStatuses() []string {
	values := deploymentv1.JobRunOutcome(0).Descriptor().Values()
	statuses := make([]string, 0, values.Len()-1)
	for i := 1; i < values.Len(); i++ {
		name := strings.TrimPrefix(string(values.Get(i).Name()), outcomePrefix)
		statuses = append(statuses, strings.ToLower(strings.ReplaceAll(name, "_", "-")))
	}
	return statuses
}

func parseOutcome(status string) (deploymentv1.JobRunOutcome, error) {
	name := outcomePrefix + strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(status), "-", "_"))
	value, known := deploymentv1.JobRunOutcome_value[name]
	if !known || value == 0 {
		return 0, fmt.Errorf("%w %q: use one of %s", errUnknownOutcome, status, strings.Join(runStatuses, ", "))
	}
	return deploymentv1.JobRunOutcome(value), nil
}

// getRun returns the run with its attempts, refusing a run of another resource.
func getRun(
	ctx context.Context,
	t cmdutil.Target,
	resource *resourcev1.Resource,
	runID string,
) (*deploymentv1.JobRun, error) {
	resp, err := t.Clients.Resource.GetJobRun(ctx, &resourcev1.GetJobRunRequest{RunId: runID})
	if err != nil {
		return nil, fmt.Errorf("get run %s: %w", runID, err)
	}
	if resp.GetRun().GetResourceId() != resource.GetId() {
		return nil, fmt.Errorf("%w: %s is not a run of %s", errRunOfOtherJob, runID, resource.GetSlug())
	}
	return resp.GetRun(), nil
}

var runHeaders = []string{"RUN", headerRegion, "TRIGGER", "SCHEDULED", "DURATION", "RESULT", "EXIT", "ATTEMPTS"}

func runRows(runs []*deploymentv1.JobRun, now time.Time) [][]string {
	rows := make([][]string, 0, len(runs))
	for _, run := range runs {
		rows = append(rows, []string{
			run.GetId(),
			run.GetRegion(),
			triggerLabel(run.GetTrigger()),
			formatTime(run.GetScheduledAt()),
			runDuration(run.GetStartedAt(), run.GetFinishedAt(), now),
			outcomeLabel(run),
			exitLabel(run.ExitCode),
			strconv.Itoa(int(run.GetAttemptCount())),
		})
	}
	return rows
}

func renderRun(w io.Writer, name string, run *deploymentv1.JobRun, now time.Time) error {
	lines := []string{
		"Job:   " + name,
		"Run:        " + run.GetId(),
		"Region:     " + run.GetRegion(),
		"Trigger:    " + triggerLabel(run.GetTrigger()),
		"Version:    " + run.GetDeploymentId(),
		"Scheduled:  " + formatTime(run.GetScheduledAt()),
		"Started:    " + formatTime(run.GetStartedAt()),
		"Finished:   " + formatTime(run.GetFinishedAt()),
		"Duration:   " + runDuration(run.GetStartedAt(), run.GetFinishedAt(), now),
		"Result:     " + outcomeLabel(run),
	}
	if by := run.GetRequestedBy().GetName(); by != "" {
		lines = append(lines, "Started by: "+by)
	}
	if message := run.GetMessage(); message != "" {
		lines = append(lines, "Message:    "+message)
	}
	if _, err := fmt.Fprintln(w, sectionStyle.Render(strings.Join(lines, "\n"))+"\n"); err != nil {
		return err
	}
	if len(run.GetAttempts()) == 0 {
		_, err := fmt.Fprintln(w, sectionStyle.Render("No attempt started yet."))
		return err
	}
	rows := make([][]string, 0, len(run.GetAttempts()))
	for i, attempt := range run.GetAttempts() {
		rows = append(rows, []string{
			strconv.Itoa(i + 1),
			attempt.GetPodName(),
			formatTime(attempt.GetStartedAt()),
			runDuration(attempt.GetStartedAt(), attempt.GetFinishedAt(), now),
			exitLabel(attempt.ExitCode),
			attempt.GetReason(),
		})
	}
	return printTable(w, []string{"ATTEMPT", "REPLICA", "STARTED", "DURATION", "EXIT", "REASON"}, rows)
}

func newRunNowCmd() *cobra.Command {
	var region string
	cmd := &cobra.Command{
		Use:   "run <name>",
		Short: "Run a job now",
		Long: `Queue one run of a job's deployed version in each region it runs in, or in --region.

A run that starts while a newer version builds uses the deployed version. A run still
queued when that build finishes uses the new one. A region runs one run at a time, so a
queued run starts once the active run ends. A paused job runs too and stays paused. With
--wait the command follows each run and exits with an error when one does not succeed.
--env or LOCO_ENV names the environment; a workspace with a single environment uses it.

Examples:
  loco resource run nightly-backup --env production
  loco resource run nightly-backup --region us-ca-1 --wait`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			asJSON := cmdutil.JSONOutput(cmd)
			wait, err := cmd.Flags().GetBool("wait")
			if err != nil {
				return fmt.Errorf("error reading wait flag: %w", err)
			}
			ctx := cmd.Context()
			t, resource, err := resolveJobInEnvironment(ctx, cmd, args[0])
			if err != nil {
				return err
			}
			req := &resourcev1.TriggerJobRunRequest{ResourceId: resource.GetId(), EnvironmentId: t.Environment.GetId()}
			if region != "" {
				req.Region = &region
			}
			resp, err := t.Clients.Resource.TriggerJobRun(ctx, req)
			if err != nil {
				return fmt.Errorf("run %q: %w", args[0], err)
			}
			out := cmd.OutOrStdout()
			if asJSON {
				if err = cmdutil.WriteJSON(out, resp); err != nil {
					return err
				}
				out = cmd.ErrOrStderr()
			}
			regions := make([]string, 0, len(resp.GetRuns()))
			for _, run := range resp.GetRuns() {
				regions = append(regions, run.GetRegion())
				if asJSON {
					continue
				}
				fmt.Fprintf(out, "Queued run %s of %s in %s (%s).\n",
					run.GetId(), args[0], run.GetRegion(), t.Environment.GetSlug())
			}
			if len(regions) > 1 {
				if err = cmdutil.WarnMultiRegionJob(cmd.ErrOrStderr(), args[0], regions); err != nil {
					return err
				}
			}
			if !wait {
				return nil
			}
			return waitRuns(ctx, t, out, resp.GetRuns())
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddEnvironmentFlag(cmd)
	cmd.Flags().StringVar(&region, "region", "", "Region to run in (defaults to every region)")
	cmdutil.AddOutputFlag(cmd)
	cmd.Flags().Bool("wait", false, "Wait until every run ends, and fail if one does not succeed")
	return cmd
}

func resolveJobInEnvironment(
	ctx context.Context,
	cmd *cobra.Command,
	name string,
) (cmdutil.Target, *resourcev1.Resource, error) {
	t, err := cmdutil.ResolveTarget(ctx, cmd)
	if err != nil {
		return cmdutil.Target{}, nil, err
	}
	if t, err = t.WithEnvironment(ctx, cmd, false); err != nil {
		return cmdutil.Target{}, nil, err
	}
	resource, err := t.Job(ctx, name)
	if err != nil {
		return cmdutil.Target{}, nil, err
	}
	return t, resource, nil
}

// waitRuns prints each run's result as it changes and returns once every run has ended.
func waitRuns(ctx context.Context, t cmdutil.Target, w io.Writer, runs []*deploymentv1.JobRun) error {
	pending := map[string]*deploymentv1.JobRun{}
	for _, run := range runs {
		pending[run.GetId()] = run
	}
	var failed []string
	for len(pending) > 0 {
		for _, id := range slices.Sorted(maps.Keys(pending)) {
			resp, err := t.Clients.Resource.GetJobRun(ctx, &resourcev1.GetJobRunRequest{RunId: id})
			if err != nil {
				return fmt.Errorf("get run %s: %w", id, err)
			}
			run := resp.GetRun()
			if run.GetOutcome() != pending[id].GetOutcome() {
				fmt.Fprintf(w, "%s: %s\n", run.GetRegion(), outcomeLabel(run))
			}
			pending[id] = run
			if !finished(run.GetOutcome()) {
				continue
			}
			delete(pending, id)
			if run.GetOutcome() != deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_SUCCEEDED {
				failed = append(failed, run.GetRegion()+": "+outcomeLabel(run))
			}
		}
		if len(pending) == 0 {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(runPollInterval):
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("%w: %s", errRunNotSucceeded, strings.Join(failed, "; "))
	}
	return nil
}

const pauseLong = `Stop starting scheduled runs of a job in one environment. Scheduled times while
paused start no run and are not recorded as missed, Run now still starts a run, and a run already going finishes.

The pause is the paused setting of the environment's configuration: applying a loco.yaml
without paused: true resumes the job. --env or LOCO_ENV names the environment; a workspace
with a single environment uses it.

Examples:
  loco resource pause nightly-backup --env production`

const resumeLong = `Start scheduled runs of a paused job again. Scheduled times that passed while it was
paused are not run.

--env or LOCO_ENV names the environment; a workspace with a single environment uses it.

Examples:
  loco resource resume nightly-backup --env production`

func newPauseCmd(paused bool) *cobra.Command {
	use, short, long := "pause <name>", "Pause a job's schedule in one environment", pauseLong
	if !paused {
		use, short, long = "resume <name>", "Resume a paused job in one environment", resumeLong
	}
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Long:  long,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			t, resource, err := resolveJobInEnvironment(ctx, cmd, args[0])
			if err != nil {
				return err
			}
			resp, err := t.Clients.Resource.SetJobPaused(ctx, &resourcev1.SetJobPausedRequest{
				ResourceId: resource.GetId(), EnvironmentId: t.Environment.GetId(), Paused: paused,
			})
			if err != nil {
				return fmt.Errorf("%s %q: %w", strings.Fields(use)[0], args[0], err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			verb := "Paused"
			if !paused {
				verb = "Resumed"
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s %s in %s.\n", verb, args[0], t.Environment.GetSlug())
			return err
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddEnvironmentFlag(cmd)
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

func cancelRun(cmd *cobra.Command, name, runID string) error {
	ctx := cmd.Context()
	t, err := cmdutil.ResolveTarget(ctx, cmd)
	if err != nil {
		return err
	}
	resource, err := t.Job(ctx, name)
	if err != nil {
		return err
	}
	if _, err = getRun(ctx, t, resource, runID); err != nil {
		return err
	}
	resp, err := t.Clients.Resource.CancelJobRun(ctx, &resourcev1.CancelJobRunRequest{RunId: runID})
	if err != nil {
		return fmt.Errorf("cancel run %s: %w", runID, err)
	}
	if cmdutil.JSONOutput(cmd) {
		return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
	}
	run, out := resp.GetRun(), cmd.OutOrStdout()
	switch {
	case run.GetOutcome() == deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_CANCELED:
		_, err = fmt.Fprintf(out, "Canceled run %s of %s in %s.\n", runID, name, run.GetRegion())
	case finished(run.GetOutcome()):
		_, err = fmt.Fprintf(out, "Run %s of %s had already ended: %s.\n", runID, name, outcomeLabel(run))
	default:
		_, err = fmt.Fprintf(out, "Stopping run %s of %s in %s; it shows canceled once its cluster stops it.\n",
			runID, name, run.GetRegion())
	}
	return err
}

func finished(outcome deploymentv1.JobRunOutcome) bool {
	switch outcome {
	case deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_SUCCEEDED,
		deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_FAILED,
		deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_TIMED_OUT,
		deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_CANCELED,
		deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_MISSED:
		return true
	default:
		return false
	}
}

// outcomeLabel is a run's result; a missed run adds its reason and the run that blocked it.
func outcomeLabel(run *deploymentv1.JobRun) string {
	label := enumLabel(run.GetOutcome().String(), outcomePrefix)
	if run.GetOutcome() != deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_MISSED {
		return label
	}
	label += ": " + enumLabel(run.GetMissedReason().String(), missedReasonPrefix)
	if blocker := run.GetBlockedByRunId(); blocker != "" {
		label += " (run " + blocker + ")"
	}
	return label
}

func enumLabel(name, prefix string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimPrefix(name, prefix)), "_", " ")
}

func triggerLabel(trigger deploymentv1.JobRunTrigger) string {
	if trigger == deploymentv1.JobRunTrigger_JOB_RUN_TRIGGER_MANUAL {
		return "manual"
	}
	return "schedule"
}

func exitLabel(code *int32) string {
	if code == nil {
		return noValue
	}
	return strconv.Itoa(int(*code))
}

func formatTime(ts *timestamppb.Timestamp) string {
	if ts == nil {
		return noValue
	}
	return ts.AsTime().UTC().Format("2006-01-02 15:04:05 UTC")
}

// runDuration is how long a run or attempt took, or has taken so far while it goes on.
func runDuration(started, ended *timestamppb.Timestamp, now time.Time) string {
	if started == nil {
		return noValue
	}
	end := now
	if ended != nil {
		end = ended.AsTime()
	}
	return end.Sub(started.AsTime()).Round(time.Second).String()
}

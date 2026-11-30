package apps

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/rpc"
	"github.com/team-loco/loco/tests/e2e/platform"
)

const (
	// cronRunTimeout covers a tick five minutes away, the Job's pod start and the run report.
	cronRunTimeout = 8 * time.Minute
	// everyFiveMinutes is the most frequent schedule the API accepts.
	everyFiveMinutes = "*/5 * * * *"
	// yearly never ticks during a test, so only Run now starts runs.
	yearly = "0 0 1 1 *"
	// pauseLead is how far a paused tick stays from the pause and the resume.
	pauseLead = 30 * time.Second
	// queuedRunHold is how long a queued run must stay pending behind an active run.
	queuedRunHold = 20 * time.Second
)

var (
	errNoMatchingRun      = errors.New("no run matches yet")
	errPausedTickRecorded = errors.New("a scheduled time while paused started or missed a run")
	errTickTooClose       = errors.New("the next scheduled time is not where the test needs it yet")
	errNotYearly          = errors.New("the next scheduled time is not the yearly one")
	errNoNextRun          = errors.New("the cluster reports no next scheduled time")
	errCronJobsRemain     = errors.New("the cron job's Jobs remain")
	errResourceRemains    = errors.New("the cron job still exists")
	queuedRun             = regexp.MustCompile(`Queued run (\S+) of`)
)

// TestACronJobRunsOnItsSchedule checks a crons-only file creates a cron job whose scheduled run
// succeeds, that a new schedule reaches the cluster, and that dropping the cron job from the file
// deletes it and its Jobs.
func TestACronJobRunsOnItsSchedule(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const app = "e2e-cron-schedule"
	marker := "cron-ran-" + platform.RandomHex(8)
	dir := t.TempDir()
	platform.WriteLocoFile(t, dir, cronFile(app, everyFiveMinutes, "sh", "-ec", "echo "+marker))
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	resourceID := w.ResourceID(t, app)

	run := waitRun(t, resourceID, w.EnvironmentID, "a scheduled run to succeed", func(run *deploymentv1.CronRun) bool {
		return run.GetTrigger() == deploymentv1.CronRunTrigger_CRON_RUN_TRIGGER_SCHEDULE &&
			run.GetOutcome() == deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_SUCCEEDED
	})
	if run.GetExitCode() != 0 || run.GetAttemptCount() != 1 {
		t.Fatalf("run = %v, want one attempt that exited 0", run)
	}
	platform.WriteLocoFile(t, dir, cronFile(app, yearly, "sh", "-ec", "echo "+marker))
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	platform.Eventually(t, cronRunTimeout, "the yearly schedule on the cluster", func(ctx context.Context) error {
		next, err := nextRunAt(ctx, w, app)
		if err != nil {
			return err
		}
		if want := nextNewYear(time.Now()); !next.Equal(want) {
			return fmt.Errorf("%w: %s, want %s", errNotYearly, next, want)
		}
		return nil
	})

	emptyFile := "version: 1\npartial: " + app + "\ncrons: {}\n"
	if err := os.WriteFile(filepath.Join(dir, locofile.FileName), []byte(emptyFile), 0o600); err != nil {
		t.Fatal(err)
	}
	w.MustLoco(t, dir, "infra", "apply", "--yes", "--confirm-destructive")
	platform.Eventually(t, cronRunTimeout, "the cron job and its Jobs to be deleted", func(ctx context.Context) error {
		_, err := w.Resource(ctx, app)
		if err == nil {
			return errResourceRemains
		}
		if !platform.IsNotFound(err) {
			return err
		}
		jobs, err := p.Kubectl(ctx, "-n", w.Namespace, "get", "jobs", "-o", "name")
		if err != nil {
			return err
		}
		if strings.Contains(jobs, resourceID) {
			return fmt.Errorf("%w:\n%s", errCronJobsRemain, jobs)
		}
		return nil
	})
}

// TestRunNowRetriesAFailedRunAndCancelsARunningOne checks Run now starts a run that fails after
// its retry with the exit code reported, that a second Run now waits while a run is active, and
// that canceling a running run stops it and starts the waiting one.
func TestRunNowRetriesAFailedRunAndCancelsARunningOne(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const app = "e2e-cron-run-now"
	dir := t.TempDir()
	file := cronFile(app, yearly, "sh", "-ec", "exit 3")
	failing := file.Crons[app]
	failing.Retries = new(int32(1))
	file.Crons[app] = failing
	platform.WriteLocoFile(t, dir, file)
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	resourceID := w.ResourceID(t, app)

	result := w.Loco(t.Context(), dir, nil, "resource", "run", app, "--wait")
	if result.Err == nil || !strings.Contains(result.Stdout, "· failed") {
		t.Fatalf("Run now of a failing job: %v\n%s", result.Err, result.Output())
	}
	failed := waitRun(t, resourceID, w.EnvironmentID, "the failed manual run", func(run *deploymentv1.CronRun) bool {
		return run.GetTrigger() == deploymentv1.CronRunTrigger_CRON_RUN_TRIGGER_MANUAL &&
			run.GetOutcome() == deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_FAILED
	})
	if failed.GetExitCode() != 3 || failed.GetAttemptCount() != 2 {
		t.Fatalf("run = %v, want two attempts that exited 3", failed)
	}

	platform.WriteLocoFile(t, dir, cronFile(app, yearly, "sh", "-ec", "sleep 600"))
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	runID := runNow(t, w, dir, app)
	waitOutcome(t, resourceID, w.EnvironmentID, runID, deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_RUNNING)

	queuedID := runNow(t, w, dir, app)
	time.Sleep(queuedRunHold)
	waitOutcome(t, resourceID, w.EnvironmentID, queuedID, deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_PENDING)

	w.MustLoco(t, dir, "resource", "cancel", app, "--run", runID)
	waitOutcome(t, resourceID, w.EnvironmentID, runID, deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_CANCELED)
	waitOutcome(t, resourceID, w.EnvironmentID, queuedID, deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_RUNNING)
	w.MustLoco(t, dir, "resource", "cancel", app, "--run", queuedID)
	waitOutcome(t, resourceID, w.EnvironmentID, queuedID, deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_CANCELED)
}

// runNow starts a run with Run now and returns its ID.
func runNow(t *testing.T, w *platform.Workspace, dir, app string) string {
	t.Helper()
	queued := w.MustLoco(t, dir, "resource", "run", app)
	match := queuedRun.FindStringSubmatch(queued.Stdout)
	if match == nil {
		t.Fatalf("Run now printed no run:\n%s", queued.Output())
	}
	return match[1]
}

// waitOutcome waits for the run to reach outcome.
func waitOutcome(t *testing.T, resourceID, environmentID, runID string, outcome deploymentv1.CronRunOutcome) {
	t.Helper()
	waitRun(t, resourceID, environmentID, "run "+runID+" "+outcome.String(), func(run *deploymentv1.CronRun) bool {
		return run.GetId() == runID && run.GetOutcome() == outcome
	})
}

// TestPausingACronJobRecordsNoMissedRuns checks a paused cron job still runs on Run now, records no
// missed run for its scheduled times, and runs on schedule again once resumed.
func TestPausingACronJobRecordsNoMissedRuns(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const app = "e2e-cron-pause"
	dir := t.TempDir()
	platform.WriteLocoFile(t, dir, cronFile(app, everyFiveMinutes, "sh", "-ec", "true"))
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	resourceID := w.ResourceID(t, app)

	// The tick the job is paused across, far enough ahead that it cannot start before the pause lands.
	var pausedTick time.Time
	platform.Eventually(t, cronRunTimeout, "a next scheduled time to pause across", func(ctx context.Context) error {
		next, err := nextRunAt(ctx, w, app)
		if err != nil {
			return err
		}
		if time.Until(next) < pauseLead {
			return errTickTooClose
		}
		pausedTick = next
		return nil
	})
	w.MustLoco(t, dir, "resource", "pause", app)
	if paused := cronActivity(t, p.User, w, resourceID); paused.GetPause().GetPausedBy() == nil ||
		len(paused.GetNextRuns()) != 0 {
		t.Fatalf("activity while paused = %v, want who paused it and no next runs", paused)
	}
	w.MustLoco(t, dir, "resource", "run", app, "--wait")
	time.Sleep(time.Until(pausedTick.Add(pauseLead)))

	w.MustLoco(t, dir, "resource", "resume", app)
	platform.Eventually(
		t,
		cronRunTimeout,
		"a next scheduled time past the paused one",
		func(ctx context.Context) error {
			next, err := nextRunAt(ctx, w, app)
			if err != nil {
				return err
			}
			if !next.After(pausedTick) {
				return errTickTooClose
			}
			return nil
		},
	)
	waitRun(t, resourceID, w.EnvironmentID, "a scheduled run after resuming", func(run *deploymentv1.CronRun) bool {
		return run.GetOutcome() == deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_SUCCEEDED &&
			run.GetScheduledAt().AsTime().After(pausedTick)
	})
	runs, err := p.User.Resource.ListCronRuns(t.Context(), &resourcev1.ListCronRunsRequest{
		ResourceId: resourceID, EnvironmentId: w.EnvironmentID,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range runs.GetRuns() {
		if run.GetScheduledAt().AsTime().Equal(pausedTick) {
			t.Fatalf("%v: %v", errPausedTickRecorded, run)
		}
	}
	activity := cronActivity(t, p.User, w, resourceID)
	if activity.GetPause() != nil || activity.GetStats().GetCounts().GetSucceeded() < 2 ||
		activity.GetLastFinishedRun() == nil || len(activity.GetNextRuns()) == 0 {
		t.Fatalf("activity after resuming = %v, want both runs counted, the last run and the next times", activity)
	}
	stranger := inviteLifecycleUser(t, p.User, p.NewTenant(t).OrgID, "cron-activity-stranger@test.local")
	if hidden := queryCronActivity(t, stranger.session, w, resourceID); len(hidden.GetCrons()) != 0 {
		t.Fatalf("activity for a user outside the workspace = %v, want none", hidden)
	}
}

// cronActivity is the cron job's activity over the last day, in 24 buckets.
func cronActivity(
	t *testing.T,
	clients *rpc.Clients,
	w *platform.Workspace,
	resourceID string,
) *resourcev1.CronActivity {
	t.Helper()
	resp := queryCronActivity(t, clients, w, resourceID)
	if len(resp.GetCrons()) != 1 {
		t.Fatalf("cron activity = %v, want the cron job", resp)
	}
	return resp.GetCrons()[0]
}

func queryCronActivity(
	t *testing.T,
	clients *rpc.Clients,
	w *platform.Workspace,
	resourceID string,
) *resourcev1.QueryCronActivityResponse {
	t.Helper()
	now := time.Now()
	resp, err := clients.Resource.QueryCronActivity(t.Context(), &resourcev1.QueryCronActivityRequest{
		EnvironmentId: w.EnvironmentID, ResourceIds: []string{resourceID},
		StartTime: timestamppb.New(now.Add(-24 * time.Hour)), EndTime: timestamppb.New(now), BucketCount: 24,
	})
	if err != nil {
		t.Fatalf("query cron activity: %v", err)
	}
	return resp
}

// TestATickDuringARunIsMissedBehindIt checks a scheduled time that comes while the previous run
// still goes is listed among the runs as missed, naming that run.
func TestATickDuringARunIsMissedBehindIt(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const app = "e2e-cron-overlap"
	dir := t.TempDir()
	platform.WriteLocoFile(t, dir, cronFile(app, everyFiveMinutes, "sh", "-ec", "sleep 330"))
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	resourceID := w.ResourceID(t, app)

	long := waitRun(t, resourceID, w.EnvironmentID, "a scheduled run to start", func(run *deploymentv1.CronRun) bool {
		return run.GetTrigger() == deploymentv1.CronRunTrigger_CRON_RUN_TRIGGER_SCHEDULE &&
			run.GetOutcome() == deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_RUNNING
	})
	waitRun(t, resourceID, w.EnvironmentID, "a tick missed behind the run", func(run *deploymentv1.CronRun) bool {
		return run.GetMissedReason() == deploymentv1.CronMissedReason_CRON_MISSED_REASON_STILL_RUNNING &&
			run.GetBlockedByRunId() == long.GetId()
	})
}

// cronFile declares one cron job of the public image in the run's region.
func cronFile(name, schedule string, command ...string) locofile.File {
	size := platform.OneReplica()
	return locofile.File{Partial: name, Crons: map[string]locofile.Cron{name: {
		Image:    p.PublicImage,
		Command:  command,
		Schedule: schedule,
		Regions:  map[string]locofile.CronRegion{p.Region: {CPU: size.CPU, Memory: size.Memory}},
	}}}
}

// waitRun waits for a run of the cron job that match accepts and returns it.
func waitRun(
	t *testing.T,
	resourceID, environmentID, what string,
	match func(*deploymentv1.CronRun) bool,
) *deploymentv1.CronRun {
	t.Helper()
	var found *deploymentv1.CronRun
	platform.Eventually(t, cronRunTimeout, what, func(ctx context.Context) error {
		runs, err := p.User.Resource.ListCronRuns(ctx, &resourcev1.ListCronRunsRequest{
			ResourceId: resourceID, EnvironmentId: environmentID,
		})
		if err != nil {
			return err
		}
		for _, run := range runs.GetRuns() {
			if match(run) {
				found = run
				return nil
			}
		}
		return fmt.Errorf("%w: %v", errNoMatchingRun, runs.GetRuns())
	})
	return found
}

// nextNewYear is the first midnight of January 1, UTC, after now: the yearly schedule's next tick.
func nextNewYear(now time.Time) time.Time {
	return time.Date(now.UTC().Year()+1, time.January, 1, 0, 0, 0, 0, time.UTC)
}

// nextRunAt is the next scheduled time the cron job's cluster reports for the run's region.
func nextRunAt(ctx context.Context, w *platform.Workspace, app string) (time.Time, error) {
	resource, err := w.Resource(ctx, app)
	if err != nil {
		return time.Time{}, err
	}
	for _, environment := range resource.GetEnvironmentStatuses() {
		for _, region := range environment.GetRegions() {
			if next := region.GetCron().GetNextRunAt(); next != nil {
				return next.AsTime(), nil
			}
		}
	}
	return time.Time{}, errNoNextRun
}

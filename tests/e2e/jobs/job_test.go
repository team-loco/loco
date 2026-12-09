package jobs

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
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/rpc"
	"github.com/team-loco/loco/tests/e2e/platform"
)

const (
	// jobRunTimeout covers a tick five minutes away, the Job's pod start and the run report.
	jobRunTimeout = 8 * time.Minute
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
	errJobsRemain         = errors.New("the job's Jobs remain")
	errResourceRemains    = errors.New("the job still exists")
	queuedRun             = regexp.MustCompile(`Queued run (\S+) of`)
)

// TestAJobRunsOnItsSchedule checks a jobs-only file creates a job whose scheduled run
// succeeds, that a new schedule reaches the cluster, and that dropping the job from the file
// deletes it and its Jobs.
func TestAJobRunsOnItsSchedule(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const app = "e2e-job-schedule"
	marker := "job-ran-" + platform.RandomHex(8)
	dir := t.TempDir()
	platform.WriteLocoFile(t, dir, jobFile(app, everyFiveMinutes, "sh", "-ec", "echo "+marker))
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	resourceID := w.ResourceID(t, app)

	run := waitRun(t, resourceID, w.EnvironmentID, "a scheduled run to succeed", func(run *deploymentv1.JobRun) bool {
		return run.GetTrigger() == deploymentv1.JobRunTrigger_JOB_RUN_TRIGGER_SCHEDULE &&
			run.GetOutcome() == deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_SUCCEEDED
	})
	if run.GetExitCode() != 0 || run.GetAttemptCount() != 1 {
		t.Fatalf("run = %v, want one attempt that exited 0", run)
	}
	platform.WriteLocoFile(t, dir, jobFile(app, yearly, "sh", "-ec", "sleep 600"))
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	platform.Eventually(t, jobRunTimeout, "the yearly schedule on the cluster", func(ctx context.Context) error {
		next, err := nextRunAt(ctx, w, app)
		if err != nil {
			return err
		}
		if want := nextNewYear(time.Now()); !next.Equal(want) {
			return fmt.Errorf("%w: %s, want %s", errNotYearly, next, want)
		}
		return nil
	})

	runID := runNow(t, w, dir, app)
	waitOutcome(t, resourceID, w.EnvironmentID, runID, deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_RUNNING)

	emptyFile := "version: 1\npartial: " + app + "\njobs: {}\n"
	if err := os.WriteFile(filepath.Join(dir, locofile.FileName), []byte(emptyFile), 0o600); err != nil {
		t.Fatal(err)
	}
	w.MustLoco(t, dir, "infra", "apply", "--yes", "--confirm-destructive")
	platform.Eventually(t, jobRunTimeout, "the job and its Jobs to be deleted", func(ctx context.Context) error {
		_, err := w.Resource(ctx, app)
		if err == nil {
			return errResourceRemains
		}
		if !platform.IsNotFound(err) {
			return err
		}
		objects, err := p.Kubectl(ctx, "-n", w.Namespace, "get", "placements,jobs,pods", "-o", "name")
		if err != nil {
			return err
		}
		if strings.Contains(objects, resourceID) {
			return fmt.Errorf("%w:\n%s", errJobsRemain, objects)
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
	const app = "e2e-job-run-now"
	dir := t.TempDir()
	file := jobFile(app, yearly, "sh", "-ec", "exit 3")
	failing := file.Jobs[app]
	failing.Retries = new(int32(1))
	file.Jobs[app] = failing
	platform.WriteLocoFile(t, dir, file)
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	resourceID := w.ResourceID(t, app)

	result := w.Loco(t.Context(), dir, nil, "resource", "run", app, "--wait")
	if result.Err == nil || !strings.Contains(result.Stdout, "· failed") {
		t.Fatalf("Run now of a failing job: %v\n%s", result.Err, result.Output())
	}
	failed := waitRun(t, resourceID, w.EnvironmentID, "the failed manual run", func(run *deploymentv1.JobRun) bool {
		return run.GetTrigger() == deploymentv1.JobRunTrigger_JOB_RUN_TRIGGER_MANUAL &&
			run.GetOutcome() == deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_FAILED
	})
	if failed.GetExitCode() != 3 || failed.GetAttemptCount() != 2 {
		t.Fatalf("run = %v, want two attempts that exited 3", failed)
	}

	platform.WriteLocoFile(t, dir, jobFile(app, yearly, "sh", "-ec", "sleep 600"))
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	runID := runNow(t, w, dir, app)
	waitOutcome(t, resourceID, w.EnvironmentID, runID, deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_RUNNING)

	queuedID := runNow(t, w, dir, app)
	time.Sleep(queuedRunHold)
	waitOutcome(t, resourceID, w.EnvironmentID, queuedID, deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_PENDING)

	w.MustLoco(t, dir, "resource", "cancel", app, "--run", runID)
	waitOutcome(t, resourceID, w.EnvironmentID, runID, deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_CANCELED)
	waitOutcome(t, resourceID, w.EnvironmentID, queuedID, deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_RUNNING)
	w.MustLoco(t, dir, "resource", "cancel", app, "--run", queuedID)
	waitOutcome(t, resourceID, w.EnvironmentID, queuedID, deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_CANCELED)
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
func waitOutcome(t *testing.T, resourceID, environmentID, runID string, outcome deploymentv1.JobRunOutcome) {
	t.Helper()
	waitRun(t, resourceID, environmentID, "run "+runID+" "+outcome.String(), func(run *deploymentv1.JobRun) bool {
		return run.GetId() == runID && run.GetOutcome() == outcome
	})
}

// TestPausingAJobRecordsNoMissedRuns checks a paused job still runs on Run now, records no
// missed run for its scheduled times, and runs on schedule again once resumed.
func TestPausingAJobRecordsNoMissedRuns(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const app = "e2e-job-pause"
	dir := t.TempDir()
	platform.WriteLocoFile(t, dir, jobFile(app, everyFiveMinutes, "sh", "-ec", "true"))
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	resourceID := w.ResourceID(t, app)

	// The tick the job is paused across, far enough ahead that it cannot start before the pause lands.
	var pausedTick time.Time
	platform.Eventually(t, jobRunTimeout, "a next scheduled time to pause across", func(ctx context.Context) error {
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
	if paused := jobActivity(t, p.User, w, resourceID); paused.GetPause().GetPausedBy() == nil ||
		len(paused.GetNextRuns()) != 0 {
		t.Fatalf("activity while paused = %v, want who paused it and no next runs", paused)
	}
	w.MustLoco(t, dir, "resource", "run", app, "--wait")
	time.Sleep(time.Until(pausedTick.Add(pauseLead)))

	w.MustLoco(t, dir, "resource", "resume", app)
	platform.Eventually(
		t,
		jobRunTimeout,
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
	waitRun(t, resourceID, w.EnvironmentID, "a scheduled run after resuming", func(run *deploymentv1.JobRun) bool {
		return run.GetOutcome() == deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_SUCCEEDED &&
			run.GetScheduledAt().AsTime().After(pausedTick)
	})
	runs, err := p.User.Resource.ListJobRuns(t.Context(), &resourcev1.ListJobRunsRequest{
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
	activity := jobActivity(t, p.User, w, resourceID)
	if activity.GetPause() != nil || activity.GetStats().GetCounts().GetSucceeded() < 2 ||
		activity.GetLastFinishedRun() == nil || len(activity.GetNextRuns()) == 0 {
		t.Fatalf("activity after resuming = %v, want both runs counted, the last run and the next times", activity)
	}
	stranger := invitedSession(t, p.NewTenant(t).OrgID, "job-activity-stranger@test.local")
	if hidden := queryJobActivity(t, stranger, w, resourceID); len(hidden.GetJobs()) != 0 {
		t.Fatalf("activity for a user outside the workspace = %v, want none", hidden)
	}
}

// invitedSession invites email to the organization and returns the clients of its CLI session.
func invitedSession(t *testing.T, orgID, email string) *rpc.Clients {
	t.Helper()
	if _, err := p.User.Org.InviteOrgMember(t.Context(), &orgv1.InviteOrgMemberRequest{
		OrgId: orgID, Email: email,
	}); err != nil {
		t.Fatal(err)
	}
	code, err := platform.ApproveCLILogin(t.Context(), p.Clients(p.ProviderToken(t, email)))
	if err != nil {
		t.Fatal(err)
	}
	exchanged, err := p.Clients("").Auth.ExchangeCLICode(t.Context(), code)
	if err != nil {
		t.Fatal(err)
	}
	return p.Clients(exchanged.GetTokens().GetAccessToken())
}

// jobActivity is the job's activity over the last day, in 24 buckets.
func jobActivity(
	t *testing.T,
	clients *rpc.Clients,
	w *platform.Workspace,
	resourceID string,
) *resourcev1.JobActivity {
	t.Helper()
	resp := queryJobActivity(t, clients, w, resourceID)
	if len(resp.GetJobs()) != 1 {
		t.Fatalf("job activity = %v, want the job", resp)
	}
	return resp.GetJobs()[0]
}

func queryJobActivity(
	t *testing.T,
	clients *rpc.Clients,
	w *platform.Workspace,
	resourceID string,
) *resourcev1.QueryJobActivityResponse {
	t.Helper()
	now := time.Now()
	resp, err := clients.Resource.QueryJobActivity(t.Context(), &resourcev1.QueryJobActivityRequest{
		EnvironmentId: w.EnvironmentID, ResourceIds: []string{resourceID},
		StartTime: timestamppb.New(now.Add(-24 * time.Hour)), EndTime: timestamppb.New(now), BucketCount: 24,
	})
	if err != nil {
		t.Fatalf("query job activity: %v", err)
	}
	return resp
}

// TestATickDuringARunIsMissedBehindIt checks a scheduled time that comes while the previous run
// still goes is listed among the runs as missed, naming that run.
func TestATickDuringARunIsMissedBehindIt(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const app = "e2e-job-overlap"
	dir := t.TempDir()
	platform.WriteLocoFile(t, dir, jobFile(app, everyFiveMinutes, "sh", "-ec", "sleep 330"))
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	resourceID := w.ResourceID(t, app)

	long := waitRun(t, resourceID, w.EnvironmentID, "a scheduled run to start", func(run *deploymentv1.JobRun) bool {
		return run.GetTrigger() == deploymentv1.JobRunTrigger_JOB_RUN_TRIGGER_SCHEDULE &&
			run.GetOutcome() == deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_RUNNING
	})
	waitRun(t, resourceID, w.EnvironmentID, "a tick missed behind the run", func(run *deploymentv1.JobRun) bool {
		return run.GetMissedReason() == deploymentv1.JobMissedReason_JOB_MISSED_REASON_STILL_RUNNING &&
			run.GetBlockedByRunId() == long.GetId()
	})
}

// jobFile declares one job of the public image in the run's region.
func jobFile(name, schedule string, command ...string) locofile.File {
	size := platform.OneReplica()
	return locofile.File{Partial: name, Jobs: map[string]locofile.Job{name: {
		Image:    p.PublicImage,
		Command:  command,
		Schedule: schedule,
		Regions:  map[string]locofile.JobRegion{p.Region: {CPU: size.CPU, Memory: size.Memory}},
	}}}
}

// waitRun waits for a run of the job that match accepts and returns it.
func waitRun(
	t *testing.T,
	resourceID, environmentID, what string,
	match func(*deploymentv1.JobRun) bool,
) *deploymentv1.JobRun {
	t.Helper()
	var found *deploymentv1.JobRun
	platform.Eventually(t, jobRunTimeout, what, func(ctx context.Context) error {
		runs, err := p.User.Resource.ListJobRuns(ctx, &resourcev1.ListJobRunsRequest{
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

// nextRunAt is the next scheduled time the job's cluster reports for the run's region.
func nextRunAt(ctx context.Context, w *platform.Workspace, app string) (time.Time, error) {
	resource, err := w.Resource(ctx, app)
	if err != nil {
		return time.Time{}, err
	}
	for _, environment := range resource.GetEnvironmentStatuses() {
		for _, region := range environment.GetRegions() {
			if next := region.GetJob().GetNextRunAt(); next != nil {
				return next.AsTime(), nil
			}
		}
	}
	return time.Time{}, errNoNextRun
}

func TestManualJobRunNow(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const app = "e2e-job-manual"
	dir := t.TempDir()
	platform.WriteLocoFile(t, dir, jobFile(app, "", "sh", "-ec", "echo manual-job"))
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	resourceID := w.ResourceID(t, app)
	if got := w.MustLoco(t, dir, "resource", "status", app); !strings.Contains(got.Output(), "Manual") {
		t.Fatalf("manual status:\n%s", got.Output())
	}
	runs, err := p.Admin.Resource.ListJobRuns(
		t.Context(),
		&resourcev1.ListJobRunsRequest{ResourceId: resourceID, EnvironmentId: w.EnvironmentID},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs.GetRuns()) != 0 {
		t.Fatalf("unrequested runs = %v", runs.GetRuns())
	}
	runID := runNow(t, w, dir, app)
	waitOutcome(t, resourceID, w.EnvironmentID, runID, deploymentv1.JobRunOutcome_JOB_RUN_OUTCOME_SUCCEEDED)
}

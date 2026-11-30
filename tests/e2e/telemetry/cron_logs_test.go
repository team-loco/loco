package telemetry

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/tests/e2e/platform"
)

// cronRunTimeout covers two runs one after the other, each with its pod start and run report.
const cronRunTimeout = 6 * time.Minute

var (
	errNoSucceededRuns = errors.New("the two runs have not both succeeded yet")
	errOtherRunsLines  = errors.New("the run's logs hold lines of other runs")
	queuedRun          = regexp.MustCompile(`Queued run (\S+) of`)
)

// TestACronRunsLogsAreReadByItsRun checks a Run now run's stdout and stderr reach the logs, and
// that loco resource logs --run reads that run's lines and not those of the run queued after it.
func TestACronRunsLogsAreReadByItsRun(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const app = "e2e-cron-logs"
	marker := "cron-ran-" + platform.RandomHex(8)
	dir := t.TempDir()
	size := platform.OneReplica()
	// Each pod prints its own name, so the lines of one run differ from every other run's.
	script := "echo " + marker + " out $(cat /etc/hostname); echo " + marker + " err $(cat /etc/hostname) >&2"
	// The yearly schedule never ticks during the test, so only Run now starts runs.
	platform.WriteLocoFile(t, dir, locofile.File{Partial: app, Crons: map[string]locofile.Cron{app: {
		Image:    p.PublicImage,
		Command:  []string{"sh", "-ec", script},
		Schedule: "0 0 1 1 *",
		Regions:  map[string]locofile.CronRegion{p.Region: {CPU: size.CPU, Memory: size.Memory}},
	}}})
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	resourceID := w.ResourceID(t, app)
	// The second run queues behind the first and starts once it ends.
	first, second := runNow(t, w, dir, app), runNow(t, w, dir, app)

	platform.Eventually(t, cronRunTimeout, "both runs to succeed", func(ctx context.Context) error {
		runs, err := p.User.Resource.ListCronRuns(ctx, &resourcev1.ListCronRunsRequest{
			ResourceId: resourceID, EnvironmentId: w.EnvironmentID,
		})
		if err != nil {
			return err
		}
		succeeded := 0
		for _, run := range runs.GetRuns() {
			ours := run.GetId() == first || run.GetId() == second
			if ours && run.GetOutcome() == deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_SUCCEEDED {
				succeeded++
			}
		}
		if succeeded != 2 {
			return fmt.Errorf("%w: %v", errNoSucceededRuns, runs.GetRuns())
		}
		return nil
	})
	waitForOwnLines(t, w, dir, app, second, marker)
	waitForOwnLines(t, w, dir, app, first, marker)
}

// waitForOwnLines waits until the run's logs hold its pod's stdout and stderr lines and no other
// run's.
func waitForOwnLines(t *testing.T, w *platform.Workspace, dir, app, runID, marker string) {
	t.Helper()
	got, err := p.User.Resource.GetCronRun(t.Context(), &resourcev1.GetCronRunRequest{RunId: runID})
	if err != nil {
		t.Fatal(err)
	}
	pod := got.GetRun().GetAttempts()[0].GetPodName()
	want := []string{marker + " out " + pod, marker + " err " + pod}
	platform.Eventually(t, cronRunTimeout, "run "+runID+"'s stdout and stderr", func(ctx context.Context) error {
		result := w.Loco(ctx, dir, nil, "resource", "logs", app, "--run", runID)
		if result.Err != nil {
			return fmt.Errorf("%w: %s", result.Err, result.Output())
		}
		for _, line := range want {
			if !strings.Contains(result.Stdout, line) {
				return fmt.Errorf("the logs lack %q:\n%s", line, result.Stdout)
			}
		}
		if strings.Count(result.Stdout, marker) != len(want) {
			return fmt.Errorf("%w:\n%s", errOtherRunsLines, result.Stdout)
		}
		return nil
	})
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

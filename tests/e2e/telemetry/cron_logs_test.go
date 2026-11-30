package telemetry

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/tests/e2e/platform"
)

// cronRunTimeout covers the Job's pod start and the run report.
const cronRunTimeout = 4 * time.Minute

var (
	errNoSucceededRun = errors.New("no run has succeeded yet")
	errOtherRunsLines = errors.New("the run's logs hold lines of other runs")
)

// TestACronRunsLogsAreReadByItsRun checks a Run now run's stdout and stderr reach the logs, and
// that loco resource logs --run reads that run's lines and no other run's.
func TestACronRunsLogsAreReadByItsRun(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const app = "e2e-cron-logs"
	marker := "cron-ran-" + platform.RandomHex(8)
	dir := t.TempDir()
	size := platform.OneReplica()
	// Each pod prints its own name, so the lines of one run differ from every other run's.
	script := "echo " + marker + " out $(cat /etc/hostname); echo " + marker + " err $(cat /etc/hostname) >&2"
	// The yearly schedule never ticks during the test, so Run now starts the only run.
	platform.WriteLocoFile(t, dir, locofile.File{Partial: app, Crons: map[string]locofile.Cron{app: {
		Image:    p.PublicImage,
		Command:  []string{"sh", "-ec", script},
		Schedule: "0 0 1 1 *",
		Regions:  map[string]locofile.CronRegion{p.Region: {CPU: size.CPU, Memory: size.Memory}},
	}}})
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	resourceID := w.ResourceID(t, app)
	w.MustLoco(t, dir, "resource", "run", app)

	var run *deploymentv1.CronRun
	platform.Eventually(t, cronRunTimeout, "the run to succeed", func(ctx context.Context) error {
		runs, err := p.User.Resource.ListCronRuns(ctx, &resourcev1.ListCronRunsRequest{
			ResourceId: resourceID, EnvironmentId: w.EnvironmentID,
		})
		if err != nil {
			return err
		}
		for _, listed := range runs.GetRuns() {
			if listed.GetOutcome() == deploymentv1.CronRunOutcome_CRON_RUN_OUTCOME_SUCCEEDED {
				run = listed
				return nil
			}
		}
		return errNoSucceededRun
	})
	got, err := p.User.Resource.GetCronRun(t.Context(), &resourcev1.GetCronRunRequest{RunId: run.GetId()})
	if err != nil {
		t.Fatal(err)
	}
	pod := got.GetRun().GetAttempts()[0].GetPodName()
	want := []string{marker + " out " + pod, marker + " err " + pod}

	platform.Eventually(t, cronRunTimeout, "the run's stdout and stderr", func(ctx context.Context) error {
		result := w.Loco(ctx, dir, nil, "resource", "logs", app, "--run", run.GetId())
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

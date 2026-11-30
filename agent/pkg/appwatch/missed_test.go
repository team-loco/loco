package appwatch

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var testTick = time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC)

func missedRange(
	reason locoControllerV1.CronMissedReason,
	from, to time.Time,
	count int32,
) locoControllerV1.CronMissedRange {
	return locoControllerV1.CronMissedRange{
		From: metav1.NewTime(from), To: metav1.NewTime(to), Count: count, Reason: reason,
	}
}

func cronApp(missed ...locoControllerV1.CronMissedRange) *locoControllerV1.Application {
	a := app(locoControllerV1.ApplicationName(testPlacementID), testPlacementID, "1")
	a.Spec.Type = locoControllerV1.ResourceTypeCron
	a.Spec.CronSpec = &locoControllerV1.CronSpec{Schedule: "*/5 * * * *"}
	a.Status.Cron = &locoControllerV1.CronStatus{NextTick: &metav1.Time{Time: testTick}, Missed: missed}
	return a
}

func TestCronStatusReportsTheNextRunAndTheHeldMissedRanges(t *testing.T) {
	w := newWatcher(nil, nil, testNamespace)
	var statuses []*agentv1.PlacementStatus
	var missed []*agentv1.CronMissedReport
	w.Attach(func(s *agentv1.PlacementStatus) { statuses = append(statuses, s) })
	w.AttachMissed(func(r *agentv1.CronMissedReport) { missed = append(missed, r) })

	w.observe(cronApp(missedRange(locoControllerV1.CronMissedStillRunning, testTick, testTick.Add(time.Minute), 2)))

	if len(statuses) != 1 || !statuses[0].GetCron().GetNextRunAt().AsTime().Equal(testTick) {
		t.Fatalf("statuses = %v, want the next run at %s", statuses, testTick)
	}
	if len(missed) != 1 || len(missed[0].GetRanges()) != 1 ||
		missed[0].GetRanges()[0].GetReason() != deploymentv1.CronMissedReason_CRON_MISSED_REASON_STILL_RUNNING ||
		missed[0].GetRanges()[0].GetCount() != 2 {
		t.Fatalf("missed = %v, want one still-running range of two ticks", missed)
	}

	w.observe(cronApp())
	var replayed []*agentv1.CronMissedReport
	w.AttachMissed(func(r *agentv1.CronMissedReport) { replayed = append(replayed, r) })()
	if len(replayed) != 0 {
		t.Fatalf("replayed = %v after the ranges were cleared, want none", replayed)
	}
}

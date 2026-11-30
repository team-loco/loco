package appwatch

import (
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var testTick = time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC)

func cronApp(missed ...locoControllerV1.CronMissedTick) *locoControllerV1.Application {
	a := app(locoControllerV1.ApplicationName(testPlacementID), testPlacementID, "1")
	a.Spec.Type = locoControllerV1.ResourceTypeCron
	a.Spec.CronSpec = &locoControllerV1.CronSpec{Schedule: "* * * * *"}
	a.Status.Cron = &locoControllerV1.CronStatus{NextTick: &metav1.Time{Time: testTick}, Missed: missed}
	return a
}

func TestCronStatusReportsTheNextRunAndTheHeldMissedTicks(t *testing.T) {
	w := newWatcher(nil, nil, testNamespace)
	var statuses []*agentv1.PlacementStatus
	var missed []*agentv1.CronMissedReport
	w.Attach(func(s *agentv1.PlacementStatus) { statuses = append(statuses, s) })
	w.AttachMissed(func(r *agentv1.CronMissedReport) { missed = append(missed, r) })

	w.observe(cronApp(locoControllerV1.CronMissedTick{
		At: metav1.NewTime(testTick), Reason: locoControllerV1.CronMissedStillRunning, BlockedBy: "job-1",
	}))

	if len(statuses) != 1 || !statuses[0].GetCron().GetNextRunAt().AsTime().Equal(testTick) {
		t.Fatalf("statuses = %v, want the next run at %s", statuses, testTick)
	}
	want := &agentv1.CronMissedTick{
		ScheduledAt:      timestamppb.New(testTick),
		Reason:           deploymentv1.CronMissedReason_CRON_MISSED_REASON_STILL_RUNNING,
		BlockedByJobName: "job-1",
	}
	if len(missed) != 1 || len(missed[0].GetTicks()) != 1 || !proto.Equal(missed[0].GetTicks()[0], want) {
		t.Fatalf("missed = %v, want one still-running tick blocked by job-1", missed)
	}

	w.observe(cronApp())
	var replayed []*agentv1.CronMissedReport
	w.AttachMissed(func(r *agentv1.CronMissedReport) { replayed = append(replayed, r) })()
	if len(replayed) != 0 {
		t.Fatalf("replayed = %v after the ticks were cleared, want none", replayed)
	}
}

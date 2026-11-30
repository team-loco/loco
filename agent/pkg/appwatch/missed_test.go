package appwatch

import (
	"context"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/team-loco/loco/agent/pkg/kube"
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
	a.Spec.CronSpec = &locoControllerV1.CronSpec{Schedule: "* * * * *"}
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

func TestClearMissedDropsOnlyTheRangesTheAckCovers(t *testing.T) {
	saved := missedRange(locoControllerV1.CronMissedPaused, testTick, testTick.Add(time.Minute), 2)
	grown := missedRange(
		locoControllerV1.CronMissedClusterDown,
		testTick.Add(time.Hour),
		testTick.Add(time.Hour+2*time.Minute),
		3,
	)
	unreported := missedRange(
		locoControllerV1.CronMissedBacklog,
		testTick.Add(2*time.Hour),
		testTick.Add(2*time.Hour),
		1,
	)
	scheme, err := kube.NewScheme()
	if err != nil {
		t.Fatal(err)
	}
	application := cronApp(saved, grown, unreported)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(application).
		WithStatusSubresource(&locoControllerV1.Application{}).Build()
	w := newWatcher(c, c, testNamespace)

	report := func(r locoControllerV1.CronMissedRange, to time.Time) *agentv1.CronMissedRange {
		return &agentv1.CronMissedRange{
			From: timestamppb.New(r.From.Time), To: timestamppb.New(to), Count: r.Count, Reason: missedReason(r.Reason),
		}
	}
	ack := &agentv1.CronMissedAck{PlacementId: testPlacementID, Ranges: []*agentv1.CronMissedRange{
		report(saved, saved.To.Time),
		report(grown, testTick.Add(time.Hour+time.Minute)),
	}}
	if err = w.ClearMissed(context.Background(), ack); err != nil {
		t.Fatalf("clear: %v", err)
	}

	live := &locoControllerV1.Application{}
	if err = c.Get(context.Background(), client.ObjectKeyFromObject(application), live); err != nil {
		t.Fatal(err)
	}
	got := live.Status.Cron.Missed
	if len(got) != 2 || got[0].Reason != grown.Reason || got[1].Reason != unreported.Reason {
		t.Fatalf("missed after the ack = %+v, want the grown and the unreported range", got)
	}
}

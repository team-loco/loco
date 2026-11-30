package controller

import (
	"testing"
	"time"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

func TestAddMissedMergesOnlyConsecutiveTicks(t *testing.T) {
	schedule, err := locov1alpha1.ParseCronSchedule("*/5 * * * *", "")
	if err != nil {
		t.Fatal(err)
	}
	var missed []locov1alpha1.CronMissedRange
	missed = addMissed(missed, schedule, locov1alpha1.CronMissedStillRunning, tick(5), tick(5), 1)
	missed = addMissed(missed, schedule, locov1alpha1.CronMissedStillRunning, tick(10), tick(15), 2)
	merged := len(missed) == 1 && missed[0].Count == 3
	if !merged || !missed[0].From.Time.Equal(tick(5)) || !missed[0].To.Time.Equal(tick(15)) {
		t.Fatalf("consecutive ticks = %+v, want one range 10:05..10:15 x3", missed)
	}
	missed = addMissed(missed, schedule, locov1alpha1.CronMissedStillRunning, tick(25), tick(25), 1)
	missed = addMissed(missed, schedule, locov1alpha1.CronMissedPaused, tick(30), tick(30), 1)
	if len(missed) != 3 {
		t.Fatalf("a gap or a new reason starts a range: %+v", missed)
	}
}

func TestAddMissedKeepsTheNewestRanges(t *testing.T) {
	schedule, err := locov1alpha1.ParseCronSchedule("*/5 * * * *", "")
	if err != nil {
		t.Fatal(err)
	}
	var missed []locov1alpha1.CronMissedRange
	for i := range cronMissedLimit + 10 {
		at := tick(10 * i)
		missed = addMissed(missed, schedule, locov1alpha1.CronMissedStillRunning, at, at, 1)
	}
	if len(missed) != cronMissedLimit {
		t.Fatalf("status holds %d ranges, want %d", len(missed), cronMissedLimit)
	}
	if newest := missed[len(missed)-1].From.Time; !newest.Equal(tick(10 * (cronMissedLimit + 9))) {
		t.Errorf("newest range starts %s, want the last one added", newest)
	}
	if oldest := missed[0].From.Time; !oldest.Equal(tick(100)) {
		t.Errorf("oldest range starts %s, want %s", oldest, tick(100))
	}
}

func TestCronJobNamesFitKubernetesLimits(t *testing.T) {
	app := &locov1alpha1.Application{
		Spec: locov1alpha1.ApplicationSpec{ResourceID: "019a6f3e-8c2b-7d41-9e5f-3b2a1c0d9e8f"},
	}
	far := time.Date(2099, time.December, 31, 23, 59, 0, 0, time.UTC)
	for _, name := range []string{cronJobName(app, far), manualJobName(app, "019a6f3e-8c2b-7d41-9e5f-3b2a1c0d9e90")} {
		// Pod names add a 6-character suffix to the Job name.
		if len(name)+6 > 63 {
			t.Errorf("%q leaves no room for pod names", name)
		}
	}
	if manualJobName(app, "a") == manualJobName(app, "b") {
		t.Error("distinct manual runs share a Job name")
	}
}

package controller

import (
	"reflect"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	testingclock "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

func TestAddMissedRecordsEachTickAndKeepsTheNewest(t *testing.T) {
	schedule, err := locov1alpha1.ParseCronSchedule("*/5 * * * *", "")
	if err != nil {
		t.Fatal(err)
	}
	missed := addMissed(nil, schedule, locov1alpha1.CronMissedStillRunning, tick(5), tick(15), "job-1")
	if len(missed) != 3 || !missed[0].At.Time.Equal(tick(5)) || !missed[2].At.Time.Equal(tick(15)) {
		t.Fatalf("ticks 10:05..10:15 = %+v, want three ticks oldest first", missed)
	}
	if missed[1].BlockedBy != "job-1" {
		t.Fatalf("a still-running tick names %q, want job-1", missed[1].BlockedBy)
	}

	last := tick(5 * (cronMissedLimit + 10))
	missed = addMissed(missed, schedule, locov1alpha1.CronMissedClusterDown, tick(20), last, "")
	if len(missed) != cronMissedLimit {
		t.Fatalf("status holds %d ticks, want %d", len(missed), cronMissedLimit)
	}
	if newest := missed[len(missed)-1].At.Time; !newest.Equal(last) {
		t.Errorf("newest tick %s, want %s", newest, last)
	}
	if oldest := missed[0].At.Time; !oldest.Equal(tick(5 * 11)) {
		t.Errorf("oldest tick %s, want %s", oldest, tick(5*11))
	}
}

func TestCronJobNamesFitKubernetesLimits(t *testing.T) {
	app := &locov1alpha1.Placement{
		Spec: locov1alpha1.PlacementSpec{
			PlacementID: testPlacementID, ResourceID: "019a6f3e-8c2b-7d41-9e5f-3b2a1c0d9e8f"},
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

func TestPruneSavedMissedRejectsInvalidAcknowledgement(t *testing.T) {
	app := &locov1alpha1.Placement{
		Annotations: map[string]string{locov1alpha1.AnnotationCronMissedSavedThrough: "bad-ack"},
		Spec: locov1alpha1.PlacementSpec{
			PlacementID: testPlacementID,
			Type:        locov1alpha1.ResourceTypeCron,
			CronSpec:    &locov1alpha1.CronSpec{Schedule: "*/5 * * * *", Suspend: true},
		},
	}
	app.Status.Cron = &locov1alpha1.CronStatus{Missed: []locov1alpha1.CronMissedTick{
		{At: metav1.NewTime(tick(5))}, {At: metav1.NewTime(tick(10))},
	}}
	original := app.DeepCopy()
	r := &PlacementReconciler{
		Client: fake.NewClientBuilder().Build(),
		Clock:  testingclock.NewFakePassiveClock(tick(20)),
	}
	result, err := r.reconcileCron(t.Context(), app, original, envSecretMount{})
	if err != nil {
		t.Fatalf("reconcile invalid acknowledgement: %v", err)
	}
	if result.RequeueAfter <= 0 || app.Status.Cron.NextTick != nil {
		t.Fatalf("paused cron did not reconcile: result=%+v, status=%+v", result, app.Status.Cron)
	}
	if app.Status.Cron.LastTick == nil || !app.Status.Cron.LastTick.Time.Equal(tick(20)) {
		t.Fatalf("cron cursor did not advance: %+v", app.Status.Cron.LastTick)
	}
	if !reflect.DeepEqual(app.Status.Cron.Missed, original.Status.Cron.Missed) {
		t.Fatalf("invalid acknowledgement changed the Placement: %+v", app.Status.Cron)
	}
}

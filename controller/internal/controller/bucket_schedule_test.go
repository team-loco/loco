package controller

import (
	"fmt"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/types"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var scheduleStart = time.Date(2027, time.January, 4, 10, 0, 0, 0, time.UTC)

// deployedBucket is a bucket placement whose pool already holds its revision.
func deployedBucket(uid string) *locov1alpha1.Placement {
	app := &locov1alpha1.Placement{UID: types.UID(uid), Generation: 3}
	app.Status.ObservedPlacementRevision = 2
	app.Status.Rollout = &locov1alpha1.RolloutStatus{Available: true, Healthy: true, DeployedRevision: 2}
	return app
}

func TestRestartedControllerSpreadsItsFirstLookAcrossTheWindow(t *testing.T) {
	var schedule bucketSchedule
	const buckets = 10000
	minutes := make([]int, 6)
	for i := range buckets {
		app := deployedBucket(fmt.Sprintf("bucket-%d", i))
		plan := schedule.plan(app, scheduleStart)
		if plan.reason != syncNotDue {
			t.Fatalf("bucket %d needs %v at once after a restart", i, plan.reason)
		}
		wait := plan.next.Sub(scheduleStart)
		if wait < 0 || wait >= bucketFirstLookWindow {
			t.Fatalf("bucket %d first looks after %v", i, wait)
		}
		minutes[int(wait/(5*time.Minute))]++
	}
	for slice, count := range minutes {
		if count < buckets/6*8/10 || count > buckets/6*12/10 {
			t.Errorf("minutes %d-%d look at %d of %d buckets: %v", slice*5, slice*5+5, count, buckets, minutes)
		}
	}
}

func TestBucketSyncFallsDueForEachReason(t *testing.T) {
	app := deployedBucket("bucket-a")
	var schedule bucketSchedule
	expiry := scheduleStart.Add(10 * time.Minute)
	schedule.record(app, scheduleStart, expiry)
	soon := scheduleStart.Add(time.Minute)

	plan := schedule.plan(app, soon)
	if plan.reason != syncNotDue || !plan.next.Equal(expiry) {
		t.Errorf("synced bucket: %+v, want nothing due until the keys expire at %v", plan, expiry)
	}
	changed := app.DeepCopy()
	changed.Generation++
	revised := app.DeepCopy()
	revised.Status.ObservedPlacementRevision++
	failed := app.DeepCopy()
	failed.Status.Rollout.Problem = &locov1alpha1.Problem{Reason: locov1alpha1.ProblemReconcileFailed}
	for _, check := range []struct {
		app  *locov1alpha1.Placement
		at   time.Time
		want syncReason
	}{
		{changed, soon, syncChanged},
		{revised, soon, syncUndeployed},
		{failed, soon, syncFailed},
		{app, expiry, syncKeysExpired},
	} {
		if got := schedule.plan(check.app, check.at).reason; got != check.want {
			t.Errorf("at %v: reason %v, want %v", check.at, got, check.want)
		}
	}
	quiet := deployedBucket("bucket-b")
	schedule.record(quiet, scheduleStart, time.Time{})
	slot := schedule.plan(quiet, scheduleStart).next
	if got := schedule.plan(quiet, slot.Add(-time.Second)).reason; got != syncNotDue {
		t.Errorf("before its repair slot: reason %v, want nothing due", got)
	}
	if got := schedule.plan(quiet, slot).reason; got != syncRepair {
		t.Errorf("at its repair slot: reason %v, want syncRepair", got)
	}
}

func TestRestartedControllerReadsKeysOnceAtItsFirstLook(t *testing.T) {
	app := deployedBucket("bucket-a")
	var schedule bucketSchedule
	first := schedule.plan(app, scheduleStart)
	plan := schedule.plan(app, first.next)
	if plan.reason != syncFirstLook {
		t.Fatalf("at the first look: reason %v, want syncFirstLook", plan.reason)
	}
	if !expiredSince(plan.lastSlot.Add(time.Minute), plan.lastSlot, first.next) {
		t.Error("keys that expired after the last slot are not revoked at the first look")
	}
	if expiredSince(plan.lastSlot.Add(-time.Minute), plan.lastSlot, first.next) {
		t.Error("keys revoked at the last slot are revoked again at the first look")
	}
	schedule.record(app, plan.lastSlot, time.Time{})
	if got := schedule.plan(app, first.next).reason; got != syncNotDue {
		t.Errorf("after the first look: reason %v, want nothing due", got)
	}
}

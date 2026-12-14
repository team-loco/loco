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

func TestRestartedControllerSpreadsRepairsAcrossThePeriod(t *testing.T) {
	var schedule bucketSchedule
	const buckets = 10000
	slots := make([]int, 6)
	for i := range buckets {
		app := deployedBucket(fmt.Sprintf("bucket-%d", i))
		due, next := schedule.due(app, time.Time{}, scheduleStart)
		if due {
			t.Fatalf("bucket %d synced at once after a restart", i)
		}
		wait := next.Sub(scheduleStart)
		if wait <= 0 || wait > bucketRepairPeriod {
			t.Fatalf("bucket %d next repairs in %v", i, wait)
		}
		slots[int(wait/time.Hour)]++
	}
	for hour, count := range slots {
		if count < buckets/6*8/10 || count > buckets/6*12/10 {
			t.Errorf("hour %d of the period repairs %d of %d buckets: %v", hour, count, buckets, slots)
		}
	}
}

func TestBucketSyncFallsDueOnChangeFailureExpiryAndRepairSlot(t *testing.T) {
	app := deployedBucket("bucket-a")
	var schedule bucketSchedule
	_, firstSlot := schedule.due(app, time.Time{}, scheduleStart)
	schedule.record(app, scheduleStart)

	if due, _ := schedule.due(app, time.Time{}, scheduleStart.Add(time.Minute)); due {
		t.Error("a synced bucket synced again")
	}
	changed := app.DeepCopy()
	changed.Generation++
	if due, _ := schedule.due(changed, time.Time{}, scheduleStart.Add(time.Minute)); !due {
		t.Error("a changed spec waited")
	}
	revised := app.DeepCopy()
	revised.Status.ObservedPlacementRevision++
	if due, _ := schedule.due(revised, time.Time{}, scheduleStart.Add(time.Minute)); !due {
		t.Error("a new revision waited")
	}
	failed := app.DeepCopy()
	failed.Status.Rollout.Problem = &locov1alpha1.Problem{Reason: locov1alpha1.ProblemReconcileFailed}
	if due, _ := schedule.due(failed, time.Time{}, scheduleStart.Add(time.Minute)); !due {
		t.Error("a failed sync waited")
	}

	expiry := scheduleStart.Add(10 * time.Minute)
	due, next := schedule.due(app, expiry, scheduleStart.Add(time.Minute))
	if due || !next.Equal(expiry) {
		t.Errorf("before the expiry: due %v, next %v; want a wait until %v", due, next, expiry)
	}
	if due, _ := schedule.due(app, expiry, expiry); !due {
		t.Error("the previous keys outlived their expiry")
	}
	if due, _ := schedule.due(app, time.Time{}, firstSlot); !due {
		t.Error("the repair slot passed without a sync")
	}
}

func TestRestartedControllerRevokesKeysThatExpiredSinceTheLastSlot(t *testing.T) {
	app := deployedBucket("bucket-a")
	var schedule bucketSchedule
	_, nextSlot := schedule.due(app, time.Time{}, scheduleStart)
	lastSlot := nextSlot.Add(-bucketRepairPeriod)
	now := lastSlot.Add(bucketRepairPeriod / 2)
	if due, _ := schedule.due(app, lastSlot.Add(time.Minute), now); !due {
		t.Error("keys that expired after the last slot kept working after a restart")
	}
	if due, _ := schedule.due(app, lastSlot.Add(-time.Minute), now); due {
		t.Error("keys revoked at the last slot are revoked again after a restart")
	}
}

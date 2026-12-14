package controller

import (
	"hash/fnv"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	// bucketRepairPeriod is how often each bucket is set up again to repair drift in the pool.
	// Buckets fall due at slots spread evenly across the period by UID, so 100,000 buckets cost
	// about five syncs a second.
	bucketRepairPeriod = 6 * time.Hour
	// bucketFirstLookWindow spreads a started controller's first read of each bucket's keys, so a
	// restart with 100,000 buckets reads about 55 Secrets a second instead of all at once.
	bucketFirstLookWindow = 30 * time.Minute
)

// syncReason is why a bucket needs attention now.
type syncReason int

const (
	syncNotDue syncReason = iota
	// syncUndeployed: the pool does not hold the placement's revision yet.
	syncUndeployed
	// syncFailed: the last sync failed.
	syncFailed
	// syncChanged: the spec changed since this controller's last sync.
	syncChanged
	// syncKeysExpired: the previous keys expired since the last sync.
	syncKeysExpired
	// syncRepair: the bucket's repair slot passed since the last sync.
	syncRepair
	// syncFirstLook: this controller has not seen the bucket since it started; it reads the keys
	// and syncs only when they expired since the bucket's last repair slot.
	syncFirstLook
)

// bucketPlan is what a bucket needs now and when it next needs anything.
type bucketPlan struct {
	reason syncReason
	next   time.Time
	// lastSlot is the bucket's latest repair slot, the sync a restarted controller assumes.
	lastSlot time.Time
}

// bucketSchedule remembers this controller's last sync of each bucket.
type bucketSchedule struct {
	mu      sync.Mutex
	started time.Time
	last    map[types.UID]bucketSync
}

type bucketSync struct {
	at             time.Time
	generation     int64
	previousExpiry time.Time
}

func (s *bucketSchedule) plan(app *locov1alpha1.Placement, now time.Time) bucketPlan {
	slot := repairSlot(app.UID, now)
	plan := bucketPlan{next: slot.Add(bucketRepairPeriod), lastSlot: slot}
	s.mu.Lock()
	if s.started.IsZero() {
		s.started = now
	}
	started := s.started
	last, synced := s.last[app.UID]
	s.mu.Unlock()

	rollout := app.Status.Rollout
	deployed := rollout != nil && rollout.DeployedRevision == app.Status.ObservedPlacementRevision
	failed := rollout != nil && rollout.Problem != nil
	switch {
	case !deployed:
		plan.reason = syncUndeployed
	case failed:
		plan.reason = syncFailed
	case !synced:
		firstLook := started.Add(spread(app.UID, bucketFirstLookWindow))
		if now.Before(firstLook) {
			plan.next = minTime(plan.next, firstLook)
			return plan
		}
		plan.reason = syncFirstLook
	case last.generation != app.Generation:
		plan.reason = syncChanged
	case expiredSince(last.previousExpiry, last.at, now):
		plan.reason = syncKeysExpired
	case slot.After(last.at):
		plan.reason = syncRepair
	case last.previousExpiry.After(now):
		plan.next = minTime(plan.next, last.previousExpiry)
	}
	return plan
}

// record notes a sync at at that left the previous keys expiring at previousExpiry.
func (s *bucketSchedule) record(app *locov1alpha1.Placement, at, previousExpiry time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == nil {
		s.last = map[types.UID]bucketSync{}
	}
	s.last[app.UID] = bucketSync{at: at, generation: app.Generation, previousExpiry: previousExpiry}
}

func (s *bucketSchedule) forget(app *locov1alpha1.Placement) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.last, app.UID)
}

// expiredSince reports whether expiry passed after since and by now.
func expiredSince(expiry, since, now time.Time) bool {
	return expiry.After(since) && !expiry.After(now)
}

// repairSlot is the latest time at or before now when the bucket's periodic repair falls.
func repairSlot(uid types.UID, now time.Time) time.Time {
	period := int64(bucketRepairPeriod)
	since := (now.UnixNano() - int64(spread(uid, bucketRepairPeriod))) % period
	if since < 0 {
		since += period
	}
	return now.Add(-time.Duration(since))
}

// spread places uid evenly within window.
func spread(uid types.UID, window time.Duration) time.Duration {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(uid))
	return time.Duration(hash.Sum64() % uint64(window))
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

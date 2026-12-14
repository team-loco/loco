package controller

import (
	"hash/fnv"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// bucketRepairPeriod is how often each bucket is set up again to repair drift in the pool. Buckets
// fall due at times spread evenly across the period by UID, so 100,000 buckets cost about five
// syncs a second and a controller restart repairs none of them at once.
const bucketRepairPeriod = 6 * time.Hour

// bucketSchedule remembers when this controller last synced each bucket. A bucket it has not synced
// since it started counts as synced at its latest repair slot; its spec revision tells whether the
// pool holds the current spec.
type bucketSchedule struct {
	mu   sync.Mutex
	last map[types.UID]bucketSync
}

type bucketSync struct {
	at         time.Time
	generation int64
}

// due reports whether the bucket needs a sync now, and when it next does: the placement changed or
// its last sync failed, its repair slot or its previous keys' expiry passed since its last sync.
func (s *bucketSchedule) due(app *locov1alpha1.Placement, previousExpiry, now time.Time) (bool, time.Time) {
	slot := repairSlot(app.UID, now)
	s.mu.Lock()
	last, synced := s.last[app.UID]
	s.mu.Unlock()
	if !synced {
		last = bucketSync{at: slot, generation: app.Generation}
	}
	next := slot.Add(bucketRepairPeriod)
	if previousExpiry.After(now) && previousExpiry.Before(next) {
		next = previousExpiry
	}
	rollout := app.Status.Rollout
	current := rollout != nil && rollout.Problem == nil &&
		rollout.DeployedRevision == app.Status.ObservedPlacementRevision && last.generation == app.Generation
	expired := previousExpiry.After(last.at) && !previousExpiry.After(now)
	return !current || slot.After(last.at) || expired, next
}

func (s *bucketSchedule) record(app *locov1alpha1.Placement, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == nil {
		s.last = map[types.UID]bucketSync{}
	}
	s.last[app.UID] = bucketSync{at: now, generation: app.Generation}
}

func (s *bucketSchedule) forget(app *locov1alpha1.Placement) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.last, app.UID)
}

// repairSlot is the latest time at or before now when the bucket's periodic repair falls.
func repairSlot(uid types.UID, now time.Time) time.Time {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(uid))
	period := int64(bucketRepairPeriod)
	offset := int64(hash.Sum64() % uint64(period))
	since := (now.UnixNano() - offset) % period
	if since < 0 {
		since += period
	}
	return now.Add(-time.Duration(since))
}

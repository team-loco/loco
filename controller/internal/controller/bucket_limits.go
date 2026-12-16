package controller

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/team-loco/loco/controller/internal/rustfs"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	// RustFS publishes sizes at the end of each scanner pass: about a minute on a small pool and 10
	// minutes at 10,000 buckets. Sizes count until they are bucketUsagePassFactor times the longest gap
	// seen between two publications old, and never less than bucketUsageMinAge.
	bucketUsageMinAge     = 30 * time.Minute
	bucketUsagePassFactor = 2

	usageReadOK     = "ok"
	usageReadFailed = "failed"
	usageReadStale  = "stale"
	usageReadEmpty  = "empty"
)

var (
	// usageReads counts the controller's reads of every bucket's size by result.
	usageReads = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "loco_controller_bucket_usage_reads_total",
		Help: "Reads of every bucket's size from the object store, by result: ok, failed, stale or empty.",
	}, []string{"result"})
)

func init() {
	metrics.Registry.MustRegister(usageReads)
}

// bucketWrites is whether a bucket's keys may write. Only the bucket's reconcile acts on it, so the
// group's policy has one writer.
type bucketWrites int

const (
	// writesUnknown: no recent usage read counted the bucket, so its keys keep the policy they hold.
	writesUnknown bucketWrites = iota
	writesAllowed
	// writesPaused: the bucket stores its limit or more; its keys read, list and delete only.
	writesPaused
	// writesOrgFull: the bucket's organization stores its bucket storage limit or more; its keys read,
	// list and delete only.
	writesOrgFull
)

// paused resolves the decision for a group whose users hold groupPolicy now.
func (w bucketWrites) paused(groupPolicy, bucket string) bool {
	if w == writesUnknown {
		return groupPolicy == pausedPolicy(bucket)
	}
	return w != writesAllowed
}

// problem is the reason a decision reports on the placement, empty for writes that go on.
func (w bucketWrites) problem() locov1alpha1.ProblemReason {
	switch w {
	case writesPaused:
		return locov1alpha1.ProblemBucketFull
	case writesOrgFull:
		return locov1alpha1.ProblemOrgStorageFull
	default:
		return ""
	}
}

// bucketUsage holds the sizes of the pool's newest publication and when the pool counted them.
type bucketUsage struct {
	mu      sync.Mutex
	sizes   map[string]int64
	counted time.Time
	// longestPass is the longest gap seen between two publications.
	longestPass time.Duration
}

// accept keeps a read the pool published after the sizes held; an older or repeated one changes
// nothing, so a read taken while the pool recounts, which leaves buckets out, never replaces a whole one.
func (u *bucketUsage) accept(usage rustfs.Usage) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !usage.Updated.After(u.counted) {
		return
	}
	if !u.counted.IsZero() {
		u.longestPass = max(u.longestPass, usage.Updated.Sub(u.counted))
	}
	u.sizes, u.counted = usage.Sizes, usage.Updated
}

// stale reports whether the held sizes are too old to change any bucket's writes.
func (u *bucketUsage) stale(now time.Time) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.staleLocked(now)
}

func (u *bucketUsage) staleLocked(now time.Time) bool {
	return now.Sub(u.counted) > max(bucketUsageMinAge, bucketUsagePassFactor*u.longestPass)
}

// forget drops a deleted bucket's size, so a bucket created again under its name starts unknown.
func (u *bucketUsage) forget(bucket string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.sizes, bucket)
}

// writes decides the bucket's writes: the API pauses every bucket of a full organization, and a bucket
// without a limit of its own never pauses itself.
func (u *bucketUsage) writes(spec *locov1alpha1.BucketSpec, now time.Time) bucketWrites {
	if spec.OrgStorageFull {
		return writesOrgFull
	}
	if spec.QuotaBytes == 0 {
		return writesAllowed
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	size, counted := u.sizes[spec.BucketName]
	switch {
	case !counted || u.staleLocked(now):
		return writesUnknown
	case size >= spec.QuotaBytes:
		return writesPaused
	default:
		return writesAllowed
	}
}

// heldWrites decides the bucket's own-limit writes from the last size the controller holds for it, however
// old: a bucket its organization's pause no longer holds keeps the decision its own limit last made.
func (u *bucketUsage) heldWrites(spec *locov1alpha1.BucketSpec) bucketWrites {
	u.mu.Lock()
	defer u.mu.Unlock()
	if size, counted := u.sizes[spec.BucketName]; counted && spec.QuotaBytes > 0 && size >= spec.QuotaBytes {
		return writesPaused
	}
	return writesAllowed
}

// watchBucketSizes reads every bucket's size from the pool in one call per interval and queues the
// buckets whose writes must pause or resume.
func (r *PlacementReconciler) watchBucketSizes(ctx context.Context) error {
	ticker := time.NewTicker(r.ObjectStore.UsageInterval)
	defer ticker.Stop()
	for {
		if err := r.checkBucketSizes(ctx); err != nil {
			slog.WarnContext(ctx, "bucket sizes not checked; no bucket's writes change", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (r *PlacementReconciler) checkBucketSizes(ctx context.Context) error {
	usage, err := r.readBucketUsage(ctx)
	if err != nil {
		usageReads.WithLabelValues(usageReadFailed).Inc()
		return err
	}
	r.bucketUsage.accept(usage)
	placements := &locov1alpha1.PlacementList{}
	if err := r.List(ctx, placements, client.UnsafeDisableDeepCopy); err != nil {
		return fmt.Errorf("list placements: %w", err)
	}
	buckets := make([]*locov1alpha1.Placement, 0, len(placements.Items))
	for i := range placements.Items {
		if placements.Items[i].Spec.BucketSpec != nil {
			buckets = append(buckets, &placements.Items[i])
		}
	}
	now := r.Clock.Now()
	switch {
	case len(buckets) > 0 && r.bucketUsage.stale(now):
		usageReads.WithLabelValues(usageReadStale).Inc()
		return fmt.Errorf("the pool last counted bucket sizes at %s", usage.Updated.Format(time.RFC3339))
	case len(buckets) > 0 && len(usage.Sizes) == 0:
		usageReads.WithLabelValues(usageReadEmpty).Inc()
		slog.WarnContext(ctx, "the pool counted no buckets", "buckets", len(buckets))
	default:
		usageReads.WithLabelValues(usageReadOK).Inc()
	}
	for _, app := range buckets {
		if !pauseOutdated(app, r.bucketUsage.writes(app.Spec.BucketSpec, now)) {
			continue
		}
		select {
		case r.bucketEvents <- event.GenericEvent{Object: app}:
		case <-ctx.Done():
			return nil
		}
	}
	return nil
}

// readBucketUsage reads every bucket's size. RustFS 1.0.7 sends about 1 KB per bucket and answered in
// 264 ms with 10.4 MB at 10,000 buckets, well inside the pool client's timeout.
func (r *PlacementReconciler) readBucketUsage(ctx context.Context) (rustfs.Usage, error) {
	store, err := r.objectStore(ctx)
	if err != nil {
		return rustfs.Usage{}, err
	}
	usage, err := store.BucketUsage(ctx)
	if err != nil {
		return rustfs.Usage{}, fmt.Errorf("read bucket sizes: %w", err)
	}
	return usage, nil
}

// pauseOutdated reports whether a usage read or the organization's limit changed the bucket's writes
// since its status last said.
func pauseOutdated(app *locov1alpha1.Placement, writes bucketWrites) bool {
	return writes != writesUnknown && writes.problem() != writesPausedReported(app)
}

// writesPausedReported reads why the bucket's last reconcile paused its writes from its status, empty when
// it did not. A failed sync's problem replaces it, and the sync's retry applies the decision again.
func writesPausedReported(app *locov1alpha1.Placement) locov1alpha1.ProblemReason {
	problem := ptr.Deref(app.Status.Rollout, locov1alpha1.RolloutStatus{}).Problem
	if problem == nil || !pausesWrites(problem.Reason) {
		return ""
	}
	return problem.Reason
}

// pausesWrites reports whether a problem is a bucket's paused writes, which leave the bucket available.
func pausesWrites(reason locov1alpha1.ProblemReason) bool {
	return reason == locov1alpha1.ProblemBucketFull || reason == locov1alpha1.ProblemOrgStorageFull
}

// reportBucketWrites shows on the placement whether, and why, the bucket's writes are paused; the bucket
// stays available, since reads and deletes still work. Writes that stay paused without a fresh decision
// keep the reason reported.
func reportBucketWrites(app *locov1alpha1.Placement, writes bucketWrites, paused bool) {
	rollout := app.Status.Rollout
	reported := writesPausedReported(app)
	reason := writes.problem()
	if !paused {
		reason = ""
	} else if reason == "" {
		reason = cmp.Or(reported, locov1alpha1.ProblemBucketFull)
	}
	if reason == reported {
		return
	}
	rollout.Problem = nil
	if reason != "" {
		rollout.Problem = &locov1alpha1.Problem{
			Reason: reason,
			Detail: pausedDetail(app, reason),
			Since:  new(metav1.Now()),
		}
	}
}

func pausedDetail(app *locov1alpha1.Placement, reason locov1alpha1.ProblemReason) string {
	if reason == locov1alpha1.ProblemOrgStorageFull {
		return "The organization's buckets together store its bucket storage limit or more."
	}
	limit := resource.NewQuantity(app.Spec.BucketSpec.QuotaBytes, resource.BinarySI)
	return fmt.Sprintf("The bucket stores its limit of %s or more.", limit)
}

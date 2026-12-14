package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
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
	// RustFS 1.0.7 sends about 1 KB per bucket and answered in 264 ms with 10.4 MB at 10,000 buckets;
	// a read may take bucketUsageTimeoutFactor times the last one, and never less than
	// bucketUsageMinTimeout.
	bucketUsageMinTimeout    = time.Minute
	bucketUsageTimeoutFactor = 10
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
	errBucketMissing = errors.New("the bucket is missing from the pool")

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
)

// paused resolves the decision for a group whose users hold groupPolicy now.
func (w bucketWrites) paused(groupPolicy, bucket string) bool {
	if w == writesUnknown {
		return groupPolicy == pausedPolicy(bucket)
	}
	return w == writesPaused
}

// bucketUsage holds the sizes of the pool's newest publication and when the pool counted them.
type bucketUsage struct {
	mu      sync.Mutex
	sizes   map[string]int64
	counted time.Time
	// longestPass is the longest gap seen between two publications.
	longestPass time.Duration
	// lastRead is how long the last read took.
	lastRead time.Duration
}

// accept keeps a read the pool published after the sizes held; an older or repeated one changes
// nothing, so a read taken while the pool recounts, which leaves buckets out, never replaces a whole one.
func (u *bucketUsage) accept(usage rustfs.Usage, took time.Duration) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.lastRead = took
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

// readTimeout bounds the next read by the last one, which grows with the bucket count.
func (u *bucketUsage) readTimeout() time.Duration {
	u.mu.Lock()
	defer u.mu.Unlock()
	return max(bucketUsageMinTimeout, bucketUsageTimeoutFactor*u.lastRead)
}

// forget drops a deleted bucket's size, so a bucket created again under its name starts unknown.
func (u *bucketUsage) forget(bucket string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.sizes, bucket)
}

func (u *bucketUsage) writes(spec *locov1alpha1.BucketSpec, now time.Time) bucketWrites {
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
	started := r.Clock.Now()
	usage, err := r.readBucketUsage(ctx)
	if err != nil {
		usageReads.WithLabelValues(usageReadFailed).Inc()
		return err
	}
	r.bucketUsage.accept(usage, r.Clock.Since(started))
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

// readBucketUsage reads every bucket's size with its own timeout: the answer grows with the bucket count.
func (r *PlacementReconciler) readBucketUsage(ctx context.Context) (rustfs.Usage, error) {
	httpClient := &http.Client{Transport: r.ObjectStore.HTTP.Transport, Timeout: r.bucketUsage.readTimeout()}
	store, err := r.objectStore(ctx, httpClient)
	if err != nil {
		return rustfs.Usage{}, err
	}
	usage, err := store.BucketUsage(ctx)
	if err != nil {
		return rustfs.Usage{}, fmt.Errorf("read bucket sizes: %w", err)
	}
	return usage, nil
}

// pauseOutdated reports whether a usage read moved the bucket across its limit since its status last
// said.
func pauseOutdated(app *locov1alpha1.Placement, writes bucketWrites) bool {
	return writes != writesUnknown && (writes == writesPaused) != writesPausedReported(app)
}

// setBucketWrites gives the keys of owner's bucket the policy writes names, and reports whether their
// writes are paused; a bucket without keys has no group to change and reports the decision.
func setBucketWrites(
	ctx context.Context,
	store *rustfs.Client,
	owner, bucket string,
	writes bucketWrites,
) (bool, error) {
	exists, err := checkOwner(ctx, store, bucket, owner)
	if err != nil {
		return false, err
	}
	if !exists {
		return false, errBucketMissing
	}
	policy := bucketPolicy(bucket)
	if writes == writesPaused {
		policy = pausedPolicy(bucket)
	}
	err = store.SetGroupPolicy(ctx, bucketPolicy(bucket), policy)
	if refused, ok := errors.AsType[*rustfs.Error](err); ok && refused.Code == codeNoSuchResource {
		err = nil
	}
	return writes == writesPaused, err
}

// writesPausedReported reads the decision the bucket's last reconcile applied from its status. A failed
// sync's problem replaces it, and the sync's retry applies the decision again.
func writesPausedReported(app *locov1alpha1.Placement) bool {
	problem := ptr.Deref(app.Status.Rollout, locov1alpha1.RolloutStatus{}).Problem
	return problem != nil && problem.Reason == locov1alpha1.ProblemBucketFull
}

// reportBucketWrites shows on the placement whether the bucket's writes are paused; the bucket stays
// available, since reads and deletes still work.
func reportBucketWrites(app *locov1alpha1.Placement, paused bool) {
	rollout := app.Status.Rollout
	reported := writesPausedReported(app)
	switch {
	case paused && !reported:
		limit := resource.NewQuantity(app.Spec.BucketSpec.QuotaBytes, resource.BinarySI)
		rollout.Problem = &locov1alpha1.Problem{
			Reason: locov1alpha1.ProblemBucketFull,
			Detail: fmt.Sprintf("The bucket stores its limit of %s or more.", limit),
			Since:  new(metav1.Now()),
		}
	case !paused && reported:
		rollout.Problem = nil
	}
}

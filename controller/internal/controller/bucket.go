package controller

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/team-loco/loco/controller/internal/rustfs"
	"github.com/team-loco/loco/controller/internal/tracing"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	bucketRetry = 30 * time.Second
	// bucketTakenRetry is how soon a bucket refused for another resource's bucket checks again.
	bucketTakenRetry = 5 * time.Minute
	// A pool that hangs holds a bucket worker for at most bucketSyncTimeout.
	bucketHTTPTimeout = 10 * time.Second
	bucketSyncTimeout = time.Minute
	// The root access key is 20 characters and the secret 40, the longest S3 servers accept.
	rootAccessBytes = 10
	rootSecretBytes = 20
	rootAccessKey   = "accessKey"
	rootSecretKey   = "secretKey"
	// rootMasterKey encrypts every user's secret key on the pool's disks.
	rootMasterKey      = "iamMasterKey"
	rootMasterKeyBytes = 32
	bucketSyncSpan     = "placement.bucket.sync"
)

var errNoObjectStore = errors.New("this cluster runs no object store for buckets")

// ObjectStoreConfig is where the controller reaches the cluster's shared RustFS pool; a zero
// Endpoint means the cluster has none.
type ObjectStoreConfig struct {
	Endpoint string
	// RootSecret names the Secret in the controller's namespace that holds the pool's root keys.
	RootSecret string
	// Region is the region the pool signs requests for.
	Region string
	// HTTP is the client of the pool's API.
	HTTP *http.Client
	// UsageInterval is how often the controller reads every bucket's size and pauses or resumes the
	// writes of those that crossed their limit.
	UsageInterval time.Duration
}

// NewObjectStoreHTTP returns the client the controller reaches the pool with; a call that hangs
// ends after ten seconds.
func NewObjectStoreHTTP() *http.Client {
	return &http.Client{Timeout: bucketHTTPTimeout}
}

// reconcileBucket makes the pool hold the bucket, its expiry rules, its policies and the users of its
// live keys when its schedule says a sync is due or a usage read moved it across its limit.
func (r *PlacementReconciler) reconcileBucket(ctx context.Context, app *locov1alpha1.Placement) (ctrl.Result, error) {
	now := r.Clock.Now()
	writes := r.bucketUsage.writes(app.Spec.BucketSpec, now)
	if writes == writesUnknown && writesPausedReported(app) == locov1alpha1.ProblemOrgStorageFull {
		// The organization's pause has lifted before a fresh read: the bucket's own limit decides from the
		// last size held.
		writes = r.bucketUsage.heldWrites(app.Spec.BucketSpec)
	}
	plan, keys, err := r.planBucketSync(ctx, app, writes, now)
	if errors.Is(err, errEnvSecretPending) {
		return ctrl.Result{RequeueAfter: envSecretRequeue}, nil
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	if plan.reason == syncNotDue {
		return ctrl.Result{RequeueAfter: plan.next.Sub(now)}, nil
	}

	store, err := r.objectStore(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}
	spec := app.Spec.BucketSpec
	var paused bool
	err = tracing.Step(ctx, bucketSyncSpan, func(ctx context.Context) (err error) {
		ctx, cancel := context.WithTimeout(ctx, bucketSyncTimeout)
		defer cancel()
		defer r.bucketNames.lock(spec.BucketName)()
		paused, err = syncBucket(ctx, store, app.Spec.ResourceID, spec, keys.pairs, writes)
		return err
	})
	if errors.Is(err, errBucketTaken) {
		setPlacementProblem(app, locov1alpha1.ProblemConfigError,
			fmt.Sprintf("bucket name %q holds another resource's bucket", spec.BucketName))
		return ctrl.Result{RequeueAfter: bucketTakenRetry}, nil
	}
	if err != nil {
		serving := servesCurrentRevision(app)
		setPlacementProblem(app, locov1alpha1.ProblemReconcileFailed, fmt.Sprintf("failed to set up bucket: %v", err))
		// A bucket that serves this revision keeps serving it while a repair fails.
		setBucketReady(app, serving)
		return ctrl.Result{RequeueAfter: bucketRetry}, nil
	}
	r.bucketSyncs.record(app, now, keys.previousExpiry)
	markBucketReady(app, now)
	reportBucketWrites(app, writes, paused)
	return ctrl.Result{RequeueAfter: r.bucketSyncs.plan(app, now).next.Sub(now)}, nil
}

// planBucketSync returns what the bucket's schedule asks for now, with its keys when a sync is due. A
// bucket whose writes must pause or resume syncs now; otherwise a controller's first look at a bucket
// syncs only when the pool may still grant expired keys.
func (r *PlacementReconciler) planBucketSync(
	ctx context.Context,
	app *locov1alpha1.Placement,
	writes bucketWrites,
	now time.Time,
) (bucketPlan, bucketKeys, error) {
	plan := r.bucketSyncs.plan(app, now)
	if pauseOutdated(app, writes) {
		plan.reason = syncWrites
	}
	if plan.reason == syncNotDue {
		return plan, bucketKeys{}, nil
	}
	var keys bucketKeys
	err := tracing.Wait(ctx, envSecretSpan, errEnvSecretPending, func(ctx context.Context) (err error) {
		keys, err = r.readBucketKeys(ctx, app, now)
		return err
	})
	if errors.Is(err, errEnvSecretPending) {
		return plan, keys, err
	}
	if err != nil {
		return plan, keys, fmt.Errorf("read bucket keys: %w", err)
	}
	if plan.reason == syncFirstLook && r.grantsOnlyLiveKeys(ctx, app, keys, now) {
		r.bucketSyncs.record(app, now, keys.previousExpiry)
		plan = r.bucketSyncs.plan(app, now)
	}
	return plan, keys, nil
}

// grantsOnlyLiveKeys reports whether the pool grants the bucket to no key but the live ones: the
// previous keys are live or absent, or the bucket's group holds only live keys. A pool it cannot
// read may grant more.
func (r *PlacementReconciler) grantsOnlyLiveKeys(
	ctx context.Context,
	app *locov1alpha1.Placement,
	keys bucketKeys,
	now time.Time,
) bool {
	if keys.previousExpiry.IsZero() || now.Before(keys.previousExpiry) {
		return true
	}
	store, err := r.objectStore(ctx)
	if err != nil {
		return false
	}
	group, err := store.Group(ctx, bucketPolicy(app.Spec.BucketSpec.BucketName))
	if err != nil {
		return false
	}
	for _, member := range group.Members {
		live := slices.ContainsFunc(keys.pairs, func(pair bucketKeyPair) bool { return pair.accessKeyID == member })
		if !live {
			return false
		}
	}
	return true
}

// bucketNameLocks serializes the pool work of each bucket name: two placements that name one
// bucket would otherwise both claim it. Names share bucketNameStripes locks.
type bucketNameLocks [bucketNameStripes]sync.Mutex

const bucketNameStripes = 64

// lock takes the lock of bucket's name and returns its release.
func (l *bucketNameLocks) lock(bucket string) func() {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(bucket))
	mu := &l[hash.Sum32()%bucketNameStripes]
	mu.Lock()
	return mu.Unlock
}

// revisionDeployed reports whether the pool holds the revision the placement names.
func revisionDeployed(app *locov1alpha1.Placement) bool {
	rollout := app.Status.Rollout
	return rollout != nil && rollout.DeployedRevision == app.Status.ObservedPlacementRevision
}

// servesCurrentRevision reports whether the bucket is available at the revision the placement names.
func servesCurrentRevision(app *locov1alpha1.Placement) bool {
	return revisionDeployed(app) && app.Status.Rollout.Available
}

// deleteBucket removes the bucket with its objects, users and policy from the pool. A bucket of
// another resource stays as it is.
func (r *PlacementReconciler) deleteBucket(ctx context.Context, app *locov1alpha1.Placement) error {
	if app.Spec.BucketSpec == nil {
		return nil
	}
	// The finalizer is taken only while the cluster runs a pool, so the pool may hold this bucket.
	if r.ObjectStore.Endpoint == "" {
		return errNoObjectStore
	}
	store, err := r.objectStore(ctx)
	if err != nil {
		return err
	}
	// The group holds every key the pool granted; the Secret adds any a failed sync left outside it.
	keys, err := r.readBucketKeys(ctx, app, r.Clock.Now())
	if err != nil {
		slog.WarnContext(ctx, "deleting a bucket without its env Secret's keys", "error", err)
	}
	accessKeys := make([]string, 0, len(keys.pairs))
	for _, pair := range keys.pairs {
		accessKeys = append(accessKeys, pair.accessKeyID)
	}
	unlock := r.bucketNames.lock(app.Spec.BucketSpec.BucketName)
	err = removeBucket(ctx, store, app.Spec.ResourceID, app.Spec.BucketSpec.BucketName, accessKeys)
	unlock()
	if errors.Is(err, errBucketTaken) {
		slog.WarnContext(ctx, "left a bucket of another resource in place", "resource", app.Spec.ResourceID)
		err = nil
	}
	if err == nil {
		r.bucketSyncs.forget(app)
		r.bucketUsage.forget(app.Spec.BucketSpec.BucketName)
	}
	return err
}

// markBucketReady records that the pool holds the revision the spec names.
func markBucketReady(app *locov1alpha1.Placement, now time.Time) {
	if app.Status.Rollout == nil {
		app.Status.Rollout = &locov1alpha1.RolloutStatus{}
	}
	rollout := app.Status.Rollout
	if !rollout.Healthy || rollout.HealthyAt == nil {
		rollout.HealthyAt = &metav1.Time{Time: now}
	}
	rollout.Healthy = true
	rollout.DeployedRevision = app.Status.ObservedPlacementRevision
	if writesPausedReported(app) == "" {
		rollout.Problem = nil
	}
	setBucketReady(app, true)
}

// setBucketReady reports the bucket as one replica, ready when the pool serves it, as the agent
// and API read every placement's readiness.
func setBucketReady(app *locov1alpha1.Placement, ready bool) {
	app.Status.Rollout.DesiredReplicas = 1
	app.Status.Rollout.Available = ready
	app.Status.ReadyReplicas = 0
	if ready {
		app.Status.ReadyReplicas = 1
	}
}

func (r *PlacementReconciler) readBucketKeys(
	ctx context.Context,
	app *locov1alpha1.Placement,
	now time.Time,
) (bucketKeys, error) {
	if app.Spec.EnvSecretRef() == nil {
		return bucketKeys{}, nil
	}
	staged, err := r.stagedEnvSecret(ctx, app)
	if err != nil {
		return bucketKeys{}, err
	}
	return parseBucketKeys(staged.Data, now)
}

// objectStore returns a client of the pool signed with its root keys.
func (r *PlacementReconciler) objectStore(ctx context.Context) (*rustfs.Client, error) {
	secret := &corev1.Secret{}
	key := client.ObjectKey{Namespace: r.LocoNamespace, Name: r.ObjectStore.RootSecret}
	if err := r.APIReader.Get(ctx, key, secret); err != nil {
		return nil, fmt.Errorf("read the object store's root keys: %w", err)
	}
	return rustfs.New(r.ObjectStore.Endpoint, r.ObjectStore.Region,
		string(secret.Data[rootAccessKey]), string(secret.Data[rootSecretKey]), r.ObjectStore.HTTP), nil
}

// ensureObjectStoreRoot generates the pool's root keys and IAM master key once; the pool's pods start
// with them, and the pool's users cannot be read without the master key.
func (r *PlacementReconciler) ensureObjectStoreRoot(ctx context.Context) error {
	key := client.ObjectKey{Namespace: r.LocoNamespace, Name: r.ObjectStore.RootSecret}
	err := r.APIReader.Get(ctx, key, &corev1.Secret{})
	if !apierrors.IsNotFound(err) {
		return err
	}
	accessKey, err := randomHex(rootAccessBytes)
	if err != nil {
		return err
	}
	secretKey, err := randomHex(rootSecretBytes)
	if err != nil {
		return err
	}
	masterKey, err := randomHex(rootMasterKeyBytes)
	if err != nil {
		return err
	}
	secret := &corev1.Secret{
		Name: key.Name, Namespace: key.Namespace,
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			rootAccessKey: []byte(accessKey), rootSecretKey: []byte(secretKey), rootMasterKey: []byte(masterKey),
		},
	}
	err = r.Create(ctx, secret)
	if client.IgnoreAlreadyExists(err) != nil {
		return fmt.Errorf("create the object store's root keys: %w", err)
	}
	return nil
}

func randomHex(size int) (string, error) {
	raw := make([]byte, size)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate credentials: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

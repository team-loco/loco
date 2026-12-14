package controller

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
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
	bucketRetry       = 30 * time.Second
	bucketHTTPTimeout = 30 * time.Second
	// The root access key is 20 characters and the secret 40, the longest S3 servers accept.
	rootAccessBytes = 10
	rootSecretBytes = 20
	rootAccessKey   = "accessKey"
	rootSecretKey   = "secretKey"
	bucketSyncSpan  = "placement.bucket.sync"
)

var (
	errNoObjectStore = errors.New("this cluster runs no object store for buckets")
	bucketHTTP       = &http.Client{Timeout: bucketHTTPTimeout}
)

// ObjectStoreConfig is where the controller reaches the cluster's shared RustFS pool; a zero
// Endpoint means the cluster has none.
type ObjectStoreConfig struct {
	Endpoint string
	// RootSecret names the Secret in the controller's namespace that holds the pool's root keys.
	RootSecret string
	// Region is the region the pool signs requests for.
	Region string
}

// reconcileBucket makes the pool hold the bucket, its quota and expiry rules, its policy and the
// users of its live keys, when the placement changed, a key pair expired or the bucket's periodic
// repair falls due.
func (r *PlacementReconciler) reconcileBucket(ctx context.Context, app *locov1alpha1.Placement) (ctrl.Result, error) {
	now := r.Clock.Now()
	var keys bucketKeys
	err := tracing.Wait(ctx, envSecretSpan, errEnvSecretPending, func(ctx context.Context) (err error) {
		keys, err = r.readBucketKeys(ctx, app, now)
		return err
	})
	if errors.Is(err, errEnvSecretPending) {
		return ctrl.Result{RequeueAfter: envSecretRequeue}, nil
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("read bucket keys: %w", err)
	}
	if due, next := r.bucketSyncs.due(app, keys.previousExpiry, now); !due {
		return ctrl.Result{RequeueAfter: next.Sub(now)}, nil
	}

	store, err := r.objectStore(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}
	err = tracing.Step(ctx, bucketSyncSpan, func(ctx context.Context) error {
		return syncBucket(ctx, store, app.Spec.BucketSpec, keys.pairs)
	})
	if err != nil {
		rollout := app.Status.Rollout
		serving := rollout != nil && rollout.Available &&
			rollout.DeployedRevision == app.Status.ObservedPlacementRevision
		setPlacementProblem(app, locov1alpha1.ProblemReconcileFailed, fmt.Sprintf("failed to set up bucket: %v", err))
		// A bucket that serves this revision keeps serving it while a repair fails.
		app.Status.Rollout.Available = serving
		return ctrl.Result{RequeueAfter: bucketRetry}, nil
	}
	r.bucketSyncs.record(app, now)
	markBucketReady(app, now)
	_, next := r.bucketSyncs.due(app, keys.previousExpiry, now)
	return ctrl.Result{RequeueAfter: next.Sub(now)}, nil
}

// deleteBucket removes the bucket with its objects, users and policy from the pool.
func (r *PlacementReconciler) deleteBucket(ctx context.Context, app *locov1alpha1.Placement) error {
	defer r.bucketSyncs.forget(app)
	if r.ObjectStore.Endpoint == "" || app.Spec.BucketSpec == nil {
		return nil
	}
	store, err := r.objectStore(ctx)
	if err != nil {
		return err
	}
	return removeBucket(ctx, store, app.Spec.BucketSpec.BucketName)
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
	rollout.Available, rollout.Healthy = true, true
	rollout.DeployedRevision = app.Status.ObservedPlacementRevision
	rollout.Problem = nil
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
		string(secret.Data[rootAccessKey]), string(secret.Data[rootSecretKey]), bucketHTTP), nil
}

// ensureObjectStoreRoot generates the pool's root keys once; the pool's pods start with them.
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
	secret := &corev1.Secret{
		Name: key.Name, Namespace: key.Namespace,
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{rootAccessKey: []byte(accessKey), rootSecretKey: []byte(secretKey)},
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

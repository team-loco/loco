package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	egv1a1 "github.com/envoyproxy/gateway/api/v1alpha1"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	metav1ac "k8s.io/client-go/applyconfigurations/meta/v1"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/utils/clock"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	crcontroller "sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	v1Gateway "sigs.k8s.io/gateway-api/apis/v1"
	gatewayac "sigs.k8s.io/gateway-api/applyconfiguration/apis/v1"

	"github.com/team-loco/loco/controller/internal/managed"
	"github.com/team-loco/loco/controller/internal/tracing"
	"github.com/team-loco/loco/internal/clip"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	labelApp                = locolabels.LabelApp
	envRegion               = "LOCO_REGION"
	envDeploymentID         = "LOCO_DEPLOYMENT_ID"
	componentPlacement      = "placement"
	servicePort             = int32(80)
	applicationPortName     = "http"
	envSecretRequeue        = 5 * time.Second
	maxConcurrentReconciles = 4
	// bucketWorkers stays under RustFS's 8 concurrent bucket mutations. Four repaired 34.7 buckets
	// a second against RustFS 1.0.7; 100,000 buckets over bucketRepairPeriod need 4.6.
	bucketWorkers = 4
	volumeWorkers = 4

	reconcileSpan       = "placement.reconcile"
	namespaceSpan       = "placement.namespace"
	networkPoliciesSpan = "placement.network_policies"
	pullSecretSpan      = "placement.pull_secret"
	envPlacementSpan    = "environment.placement"
	exclusionsSpan      = "placement.egress_exclusions"
	envSecretSpan       = "placement.env_secret"
	serviceAccountSpan  = "placement.service_account"
	deploymentSpan      = "placement.deployment"
	replicasSpan        = "placement.replicas"
	autoscalerSpan      = "placement.autoscaler"
	serviceSpan         = "placement.service"
	privateServiceSpan  = "placement.private_service"
	gatewayPolicySpan   = "placement.gateway_policy"
	routeSpan           = "placement.route"
	statusSpan          = "placement.status"
	resourceIDAttr      = "loco.resource.id"
	placementIDAttr     = "loco.placement.id"
	deploymentIDAttr    = "loco.deployment.id"
)

var (
	errEnvSecretPending   = errors.New("the staging env secret does not hold the referenced revision")
	errEnvSecretPlacement = errors.New("the staging env secret belongs to another placement")
)

// PlacementReconciler reconciles a Placement object
type PlacementReconciler struct {
	podEventsMu sync.Mutex
	// Group by owner so rollout observation never scans unrelated Placements.
	podEvents   map[types.NamespacedName][]podEvent
	deletedMu   sync.Mutex
	deletedPods map[types.NamespacedName]map[types.UID]deletedReplica
	client.Client
	APIReader client.Reader
	Scheme    *runtime.Scheme

	LocoNamespace     string
	PullSecretName    string
	RegistryTokenMode bool
	Gateway           string

	Telemetry TelemetryConfig
	// MinReadySeconds is how long a new replica must stay ready before the rollout
	// counts it and replaces an old one, so a replica that crashes soon after it
	// starts never displaces the version that is serving.
	MinReadySeconds int32
	// DrainSeconds keeps a terminating service listening while routing withdraws its endpoint.
	DrainSeconds int32
	// HealthyAfter is how long every current replica must go without a restart before the rollout is healthy.
	HealthyAfter time.Duration
	// Clock is the time job schedules run against; SetupWithManager defaults it to the real clock.
	Clock clock.PassiveClock

	ObjectStore ObjectStoreConfig
	// VolumeStorageClass is the class new volumes' disks come from; empty when the cluster has none.
	VolumeStorageClass string
	// VolumeReservePercent is the share of each server's storage pool that volumes are never promised.
	VolumeReservePercent int64
	volumeGrows          volumeGrows
	bucketSyncs          bucketSchedule
	bucketNames          bucketNameLocks
}

// +kubebuilder:rbac:groups=infra.loco.io,resources=placements,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=infra.loco.io,resources=placements/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=infra.loco.io,resources=placements/finalizers,verbs=update
// +kubebuilder:rbac:groups=core,resources=namespaces,verbs=get;create;list;watch;update;patch
// +kubebuilder:rbac:groups=core,resources=secrets,verbs=get;create;list;watch;patch;update;delete
// +kubebuilder:rbac:groups=core,resources=serviceaccounts,verbs=get;create;list;watch;patch;delete
// +kubebuilder:rbac:groups=autoscaling,resources=horizontalpodautoscalers,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;create;list;watch;patch;update;delete
// +kubebuilder:rbac:groups=apps,resources=replicasets,verbs=list;watch;patch
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=get;list;watch
// +kubebuilder:rbac:groups=core,resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups=core,resources=services,verbs=get;create;list;watch;patch;update;delete
// +kubebuilder:rbac:groups=gateway.networking.k8s.io,resources=httproutes,verbs=get;create;list;watch;patch;update;delete
// +kubebuilder:rbac:groups=gateway.envoyproxy.io,resources=backendtrafficpolicies,verbs=get;create;patch;delete
// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;create;list;watch;patch;update;delete
// +kubebuilder:rbac:groups=core,resources=nodes,verbs=get;list;watch
// +kubebuilder:rbac:groups=networking.k8s.io,resources=servicecidrs,verbs=get;list;watch
// +kubebuilder:rbac:groups=core,resources=persistentvolumeclaims,verbs=get;create;list;watch;patch;delete
// +kubebuilder:rbac:groups=core,resources=persistentvolumes,verbs=get;list;watch
// +kubebuilder:rbac:groups=storage.k8s.io,resources=storageclasses,verbs=get;list
// +kubebuilder:rbac:groups=storage.k8s.io,resources=csistoragecapacities,verbs=list
// +kubebuilder:rbac:groups=local.openebs.io,resources=lvmnodes,verbs=list

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
func (r *PlacementReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	return tracing.Reconcile(ctx, reconcileSpan, req, func(ctx context.Context) (ctrl.Result, error) {
		return r.reconcile(ctx, req)
	})
}

func (r *PlacementReconciler) reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	slog.DebugContext(ctx, "reconciling Placement", "namespace", req.Namespace, "name", req.Name)
	// Expire this owner's retained pods even if a read, validation or resource step exits early.
	r.deletedMu.Lock()
	r.pruneDeletedPods(req.NamespacedName, time.Now())
	r.deletedMu.Unlock()

	// The cache can lag a stop the previous reconcile recorded, and the objects applied follow it.
	app := &locov1alpha1.Placement{}
	if err := r.APIReader.Get(ctx, req.NamespacedName, app); err != nil {
		if apierrors.IsNotFound(err) {
			r.podEventsMu.Lock()
			delete(r.podEvents, req.NamespacedName)
			r.podEventsMu.Unlock()
			r.deletedMu.Lock()
			delete(r.deletedPods, req.NamespacedName)
			r.deletedMu.Unlock()
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("fetch Placement: %w", err)
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attribute.String(resourceIDAttr, app.Spec.ResourceID),
		attribute.String(placementIDAttr, app.PlacementID()),
		attribute.String(deploymentIDAttr, app.Spec.DeploymentID),
	)
	tracing.Link(ctx, app.Annotations[locov1alpha1.KeyTraceparent])

	// The garbage collector removes a deleting Placement's objects through their owner references;
	// a bucket's pool state waits on its finalizer.
	if !app.DeletionTimestamp.IsZero() {
		return r.handleDeletion(ctx, app)
	}

	// validate early to prevent nil panics. Same validator the API runs before dispatching
	// a deploy, so this only fires for Placements written directly against the cluster.
	if err := app.Spec.Validate(); err != nil {
		// Terminal validation errors have no automatic retry to expire these diagnostic copies.
		r.deletedMu.Lock()
		delete(r.deletedPods, req.NamespacedName)
		r.deletedMu.Unlock()
		return r.failConfig(ctx, app, fmt.Errorf("invalid Placement spec: %w", err),
			fmt.Sprintf("validation failed: %v", err))
	}

	if app.Spec.Type == locov1alpha1.ResourceTypeBucket {
		if r.ObjectStore.Endpoint == "" {
			return r.failConfig(ctx, app, errNoObjectStore, errNoObjectStore.Error())
		}
		if err := r.ensureBucketFinalizer(ctx, app); err != nil {
			return ctrl.Result{}, err
		}
	}

	original := app.DeepCopy()
	observePlacementRevision(app)
	result, err := r.reconcileWorkload(ctx, app, original)
	if wait := waitFor(err); wait > 0 {
		slog.DebugContext(ctx, "waiting to reconcile", "resource", app.Name, "error", err)
		result, err = ctrl.Result{RequeueAfter: wait}, nil
		// A new revision is reported once a reconcile gets past its waits.
		if app.Status.ObservedPlacementRevision != original.Status.ObservedPlacementRevision {
			app.Status = original.Status
		}
	}
	if err != nil {
		message := fmt.Sprintf("failed to %v", err)
		setPlacementProblem(app, locov1alpha1.ProblemReconcileFailed, message)
	}

	statusErr := tracing.Step(ctx, statusSpan, func(ctx context.Context) error {
		return r.patchStatus(ctx, app, original)
	})
	if statusErr != nil {
		return ctrl.Result{}, errors.Join(err, statusErr)
	}

	slog.DebugContext(ctx, "reconcile complete", "resource", app.Name)
	return result, err
}

// waitFor is how long to wait before reconciling again when err is something that arrives by itself,
// 0 for any other error.
func waitFor(err error) time.Duration {
	switch {
	case errors.Is(err, errCacheBehind):
		return cacheBehindRequeue
	case errors.Is(err, errRegistryPullSecretPending):
		return registryPullSecretRequeue
	case errors.Is(err, errEnvSecretPending):
		return envSecretRequeue
	case errors.Is(err, errVolumeRestoring):
		return volumeRestoreRecheck
	case errors.Is(err, errVolumeExpected):
		return cacheBehindRequeue
	default:
		return 0
	}
}

// reconcileWorkload runs the steps every resource type shares, then the type's own; original is the
// status last written, which the job path moves forward with each write it commits.
func (r *PlacementReconciler) reconcileWorkload(
	ctx context.Context,
	app *locov1alpha1.Placement,
	original *locov1alpha1.Placement,
) (ctrl.Result, error) {
	if app.Spec.Type == locov1alpha1.ResourceTypeBucket {
		return r.reconcileBucket(ctx, app)
	}
	if app.Spec.Type == locov1alpha1.ResourceTypeVolume {
		return r.reconcileVolume(ctx, app)
	}
	if app.Spec.Type == locov1alpha1.ResourceTypeJob {
		envSecret, err := r.preparePods(ctx, app)
		if err != nil {
			return ctrl.Result{}, err
		}
		return r.reconcileJob(ctx, app, original, envSecret)
	}
	// Taken before the spec steps, so any change after this read, theirs included, sends the next reconcile back.
	applied, err := r.appliedSpec(ctx, app)
	if err != nil {
		return ctrl.Result{}, err
	}
	// A stopped revision's ReplicaSets are emptied again on every reconcile, which is spec work.
	if applied == app.Status.AppliedSpec && stoppedRevision(app) == nil {
		result, stopped, observeErr := r.observeService(ctx, app)
		if !stopped {
			trace.SpanFromContext(ctx).SetAttributes(attribute.Bool("loco.reconcile.status_only", true))
			return result, observeErr
		}
	}
	envSecret, err := r.preparePods(ctx, app)
	if err != nil {
		return ctrl.Result{}, err
	}
	result, err := r.reconcileService(ctx, app, envSecret)
	if err == nil {
		app.Status.AppliedSpec = applied
	}
	return result, err
}

// observeService refreshes a service's status from the cache while its applied objects are current. It reports
// whether the observation stopped the revision, which the spec steps must then act on.
func (r *PlacementReconciler) observeService(
	ctx context.Context,
	app *locov1alpha1.Placement,
) (ctrl.Result, bool, error) {
	var deployment appsv1.Deployment
	key := client.ObjectKey{Namespace: app.Namespace, Name: locov1alpha1.PlacementName(app.Spec.ResourceID)}
	if err := r.Get(ctx, key, &deployment); err != nil {
		return ctrl.Result{}, false, fmt.Errorf("get cached deployment %s: %w", key, err)
	}
	dep, err := deploymentApplyConfiguration(&deployment)
	if err != nil {
		return ctrl.Result{}, false, err
	}
	var next observationDeadline
	if err = tracing.Step(ctx, replicasSpan, func(ctx context.Context) error {
		var observeErr error
		next, observeErr = r.observeReplicas(ctx, app, dep, time.Now())
		return observeErr
	}); err != nil {
		return ctrl.Result{}, false, err
	}
	if stoppedRevision(app) != nil {
		return ctrl.Result{}, true, nil
	}
	setReadyReplicas(app)
	if err := r.pruneServiceEnvSecrets(ctx, app); err != nil {
		return ctrl.Result{}, false, err
	}
	return observationResult(ctx, next), false, nil
}

// preparePods ensures what a pod of any type needs.
func (r *PlacementReconciler) preparePods(
	ctx context.Context,
	app *locov1alpha1.Placement,
) (envSecretMount, error) {
	if err := r.ensureEnvironment(ctx, app); err != nil {
		return envSecretMount{}, err
	}

	if err := r.awaitVolume(ctx, app); err != nil {
		return envSecretMount{}, err
	}

	err := tracing.Wait(ctx, pullSecretSpan, errRegistryPullSecretPending, func(ctx context.Context) error {
		return r.ensureWorkspacePullSecret(ctx, app)
	})
	if err != nil {
		return envSecretMount{}, fmt.Errorf("ensure workspace pull secret: %w", err)
	}

	var envSecret envSecretMount
	err = tracing.Wait(ctx, envSecretSpan, errEnvSecretPending, func(ctx context.Context) (err error) {
		envSecret, err = r.ensureEnvSecret(ctx, app)
		return err
	})
	if err != nil {
		return envSecretMount{}, fmt.Errorf("ensure secrets: %w", err)
	}

	err = tracing.Step(ctx, serviceAccountSpan, func(ctx context.Context) error {
		return r.ensureServiceAccount(ctx, app)
	})
	if err != nil {
		return envSecretMount{}, fmt.Errorf("ensure service account: %w", err)
	}
	return envSecret, nil
}

func (r *PlacementReconciler) reconcileService(
	ctx context.Context,
	app *locov1alpha1.Placement,
	envSecret envSecretMount,
) (ctrl.Result, error) {
	var dep *appsv1ac.DeploymentApplyConfiguration
	applyDeployment := func(ctx context.Context) (err error) {
		dep, err = r.ensureDeployment(ctx, app, envSecret)
		return err
	}
	err := tracing.Step(ctx, deploymentSpan, applyDeployment)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("ensure deployment: %w", err)
	}
	stopped := stoppedRevision(app) != nil
	var next observationDeadline
	if err = tracing.Step(ctx, replicasSpan, func(ctx context.Context) error {
		var observeErr error
		next, observeErr = r.observeReplicas(ctx, app, dep, time.Now())
		return observeErr
	}); err != nil {
		return ctrl.Result{}, err
	}
	if !stopped && stoppedRevision(app) != nil {
		if err = tracing.Step(ctx, deploymentSpan, applyDeployment); err != nil {
			return ctrl.Result{}, fmt.Errorf("stop deployment: %w", err)
		}
	}
	if err = tracing.Step(ctx, autoscalerSpan, func(ctx context.Context) error {
		return r.ensureAutoscaler(ctx, app, dep)
	}); err != nil {
		return ctrl.Result{}, err
	}
	setReadyReplicas(app)

	err = tracing.Step(ctx, serviceSpan, func(ctx context.Context) error {
		return r.ensureService(ctx, app)
	})
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("ensure service: %w", err)
	}

	err = tracing.Step(ctx, privateServiceSpan, func(ctx context.Context) error {
		return r.ensurePrivateService(ctx, app)
	})
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("ensure private service: %w", err)
	}

	err = tracing.Step(ctx, gatewayPolicySpan, func(ctx context.Context) error {
		return r.ensureGatewayIngressPolicy(ctx, app)
	})
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("ensure gateway ingress policy: %w", err)
	}

	err = tracing.Step(ctx, routeSpan, func(ctx context.Context) error {
		return r.ensureHTTPRoute(ctx, app)
	})
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("ensure HTTP route: %w", err)
	}

	if err := r.pruneServiceEnvSecrets(ctx, app); err != nil {
		return ctrl.Result{}, err
	}
	return observationResult(ctx, next), nil
}

// observationResult requeues for the next time-driven rollout transition, if any.
func observationResult(ctx context.Context, next observationDeadline) ctrl.Result {
	if next.at.IsZero() {
		trace.SpanFromContext(ctx).SetAttributes(attribute.String("loco.reconcile.reason", "watch"))
		return ctrl.Result{}
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attribute.String("loco.reconcile.reason", next.reason),
		attribute.String("loco.reconcile.next_at", next.at.Format(time.RFC3339Nano)),
	)
	return ctrl.Result{RequeueAfter: max(time.Until(next.at), time.Nanosecond)}
}

// observePlacementRevision records the revision the status describes. A new revision starts without
// the verdicts on the one before it.
func observePlacementRevision(app *locov1alpha1.Placement) {
	revision, ok := app.PlacementRevision()
	if !ok {
		return
	}
	if rollout := app.Status.Rollout; rollout != nil && app.Status.ObservedPlacementRevision != revision {
		rollout.Stopped = nil
		rollout.Problem = nil
		// A job writes its status to claim a run before it accepts the revision, and stays healthy.
		if app.Spec.Type != locov1alpha1.ResourceTypeJob {
			rollout.Available = false
			rollout.Healthy = false
			rollout.HealthyAt = nil
		}
	}
	app.Status.ObservedPlacementRevision = revision
	app.Status.ObservedDeploymentID = app.Spec.DeploymentID
}

func setPlacementProblem(app *locov1alpha1.Placement, reason locov1alpha1.ProblemReason, detail string) {
	if app.Status.Rollout == nil {
		app.Status.Rollout = &locov1alpha1.RolloutStatus{}
	}
	since := new(metav1.Now())
	if old := app.Status.Rollout.Problem; old != nil && old.Reason == reason {
		since = old.Since
	}
	app.Status.Rollout.Available = false
	app.Status.Rollout.Problem = &locov1alpha1.Problem{Reason: reason, Detail: clip.Bytes(detail, 1024), Since: since}
}

func (r *PlacementReconciler) patchStatus(
	ctx context.Context,
	app *locov1alpha1.Placement,
	original *locov1alpha1.Placement,
) error {
	if equality.Semantic.DeepEqual(original.Status, app.Status) {
		return nil
	}
	// A cached copy can predate our own last status write; the lock makes that patch conflict instead of restamping it.
	patch := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})
	if err := r.Status().Patch(ctx, app, patch); err != nil {
		return fmt.Errorf("patch Placement status: %w", err)
	}
	logRolloutChange(ctx, original, app)
	return nil
}

func logRolloutChange(ctx context.Context, original, app *locov1alpha1.Placement) {
	current, previous := app.Status.Rollout, original.Status.Rollout
	if current == nil {
		return
	}
	attrs := rolloutLogAttributes(current)
	if previous != nil && equality.Semantic.DeepEqual(attrs, rolloutLogAttributes(previous)) {
		return
	}
	attrs = append(attrs, "resource", app.Spec.ResourceID, "placement", app.PlacementID())
	slog.InfoContext(ctx, "placement rollout changed", attrs...)
}

func rolloutLogAttributes(rollout *locov1alpha1.RolloutStatus) []any {
	attrs := []any{"available", rollout.Available, "healthy", rollout.Healthy,
		"proven_revision", rollout.ProvenRevision, "stopped", rollout.Stopped != nil}
	if rollout.Problem != nil {
		attrs = append(attrs, "reason", string(rollout.Problem.Reason), "detail", rollout.Problem.Detail)
	}
	return attrs
}

// ensureBucketFinalizer holds a bucket Placement until its pool state is removed, which no owner
// reference reaches.
func (r *PlacementReconciler) ensureBucketFinalizer(ctx context.Context, app *locov1alpha1.Placement) error {
	if controllerutil.ContainsFinalizer(app, locov1alpha1.FinalizerBucketCleanup) {
		return nil
	}
	original := app.DeepCopy()
	controllerutil.AddFinalizer(app, locov1alpha1.FinalizerBucketCleanup)
	if err := r.Patch(ctx, app, client.MergeFrom(original)); err != nil {
		return fmt.Errorf("add finalizer: %w", err)
	}
	return nil
}

// handleDeletion removes a deleting bucket's pool state, then releases the Placement.
func (r *PlacementReconciler) handleDeletion(
	ctx context.Context,
	app *locov1alpha1.Placement,
) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(app, locov1alpha1.FinalizerBucketCleanup) {
		return ctrl.Result{}, nil
	}
	err := r.deleteBucket(ctx, app)
	if errors.Is(err, errNoObjectStore) {
		return r.failConfig(ctx, app, err, "cannot delete the bucket: "+err.Error())
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("delete bucket: %w", err)
	}

	original := app.DeepCopy()
	controllerutil.RemoveFinalizer(app, locov1alpha1.FinalizerBucketCleanup)
	// A merge patch replaces the whole list, so the resource version keeps it from restoring one the
	// garbage collector removed.
	patch := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})
	if err := r.Patch(ctx, app, patch); err != nil {
		return ctrl.Result{}, fmt.Errorf("remove finalizer: %w", err)
	}
	return ctrl.Result{}, nil
}

func getRouteName(app *locov1alpha1.Placement) string {
	return fmt.Sprintf("%s-route", locov1alpha1.PlacementName(app.Spec.ResourceID))
}

func getGatewayPolicyName(app *locov1alpha1.Placement) string {
	return fmt.Sprintf("%s-gateway", locov1alpha1.PlacementName(app.Spec.ResourceID))
}

func getInternalDomain(app *locov1alpha1.Placement, namespace string) string {
	return fmt.Sprintf("%s.%s.svc", locov1alpha1.PlacementName(app.Spec.ResourceID), namespace)
}

func managedLabels(app *locov1alpha1.Placement) map[string]string {
	name := locov1alpha1.PlacementName(app.Spec.ResourceID)
	return map[string]string{
		labelApp:                  name,
		locolabels.LabelManagedBy: locolabels.ControllerManagedBy,
	}
}

func workloadLabels(app *locov1alpha1.Placement) map[string]string {
	labels := managedLabels(app)
	labels[locolabels.LabelOrganizationID] = app.Spec.OrganizationID
	labels[locolabels.LabelWorkspaceID] = app.Spec.WorkspaceID
	labels[locolabels.LabelResourceID] = app.Spec.ResourceID
	labels[locolabels.LabelEnvironmentID] = app.Spec.EnvironmentID
	return labels
}

func placementOwner(app *locov1alpha1.Placement) *metav1ac.OwnerReferenceApplyConfiguration {
	return metav1ac.OwnerReference().WithAPIVersion(locov1alpha1.GroupVersion.String()).
		WithKind("Placement").WithName(app.Name).WithUID(app.UID).WithController(true).WithBlockOwnerDeletion(true)
}

type envSecretMount struct {
	Mounted  bool
	Name     string
	Checksum string
	Names    []string
}

// failConfig records a config error the Placement's spec causes and stops retrying it.
func (r *PlacementReconciler) failConfig(
	ctx context.Context,
	app *locov1alpha1.Placement,
	err error,
	message string,
) (ctrl.Result, error) {
	original := app.DeepCopy()
	observePlacementRevision(app)
	setPlacementProblem(app, locov1alpha1.ProblemConfigError, message)
	statusErr := r.patchStatus(ctx, app, original)
	return ctrl.Result{}, reconcile.TerminalError(errors.Join(err, statusErr))
}

// ensureEnvSecret copies the staged values into the referenced workload revision.
func (r *PlacementReconciler) ensureEnvSecret(
	ctx context.Context,
	app *locov1alpha1.Placement,
) (envSecretMount, error) {
	ref := app.Spec.EnvSecretRef()
	if ref == nil {
		return envSecretMount{}, nil
	}
	staged, err := r.stagedEnvSecret(ctx, app)
	if err != nil {
		return envSecretMount{}, err
	}
	name := locov1alpha1.PlacementEnvSecretName(&app.Spec, ref.Revision)
	if app.Spec.ServiceSpec != nil {
		reused, err := r.serviceEnvSecretName(ctx, app, staged.Data)
		if err != nil {
			return envSecretMount{}, err
		}
		if reused != name {
			names := slices.Sorted(maps.Keys(staged.Data))
			return envSecretMount{
				Mounted:  true,
				Name:     reused,
				Checksum: envChecksum(staged.Data, names),
				Names:    names,
			}, nil
		}
	}
	labels := managedLabels(app)
	labels[locov1alpha1.KeyPlacementRevision] = strconv.FormatInt(ref.Revision, 10)
	copied := corev1ac.Secret(name, app.Namespace).
		WithLabels(labels).
		WithOwnerReferences(placementOwner(app)).
		WithType(corev1.SecretTypeOpaque).
		WithData(staged.Data)
	if err := r.Apply(ctx, copied, managed.ApplyOptions()...); err != nil {
		return envSecretMount{}, fmt.Errorf("copy env Secret %s/%s: %w", app.Namespace, name, err)
	}
	names := slices.Sorted(maps.Keys(staged.Data))
	return envSecretMount{Mounted: true, Name: name, Checksum: envChecksum(staged.Data, names), Names: names}, nil
}

// stagedEnvSecret reads the env Secret the agent staged for the referenced revision.
func (r *PlacementReconciler) stagedEnvSecret(
	ctx context.Context,
	app *locov1alpha1.Placement,
) (*corev1.Secret, error) {
	ref := app.Spec.EnvSecretRef()
	staged := &corev1.Secret{}
	key := client.ObjectKey{Namespace: r.LocoNamespace, Name: ref.Name}
	if err := r.APIReader.Get(ctx, key, staged); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, errEnvSecretPending
		}
		return nil, fmt.Errorf("get staged env Secret %s: %w", key, err)
	}
	if staged.Labels[locov1alpha1.KeyPlacementID] != app.Spec.PlacementID {
		return nil, fmt.Errorf("%w: %s", errEnvSecretPlacement, key)
	}
	revision, ok := locov1alpha1.EnvSecretRevision(staged.Labels)
	if !ok || revision != ref.Revision {
		return nil, errEnvSecretPending
	}
	return staged, nil
}

// envChecksum digests the secret values, so the pod template changes exactly when they do.
func envChecksum(data map[string][]byte, names []string) string {
	hash := sha256.New()
	for _, name := range names {
		fmt.Fprintf(hash, "%d:%s%d:", len(name), name, len(data[name]))
		hash.Write(data[name])
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// ensureServiceAccount ensures the service account exists for the deployment and references image pull secret
func (r *PlacementReconciler) ensureServiceAccount(ctx context.Context, app *locov1alpha1.Placement) error {
	name := locov1alpha1.PlacementName(app.Spec.ResourceID)
	namespace := app.Namespace

	slog.DebugContext(ctx, "ensuring service account", "namespace", namespace, "name", name)

	labels := managedLabels(app)
	sa := corev1ac.ServiceAccount(name, namespace).
		WithLabels(labels).
		WithOwnerReferences(placementOwner(app)).
		WithAutomountServiceAccountToken(false)
	if r.copiesPullSecret() {
		pullSecret := corev1ac.LocalObjectReference().WithName(workspacePullSecretName)
		sa.WithImagePullSecrets(pullSecret)
	}

	opts := managed.ApplyOptions()
	if err := r.Apply(ctx, sa, opts...); err != nil {
		return fmt.Errorf("apply service account %s/%s: %w", namespace, name, err)
	}
	return nil
}

// ensureService ensures the Kubernetes service exists for the deployment
func (r *PlacementReconciler) ensureService(ctx context.Context, app *locov1alpha1.Placement) error {
	name := locov1alpha1.PlacementName(app.Spec.ResourceID)
	namespace := app.Namespace
	if app.Spec.ServiceSpec.Deployment.Port == nil {
		svc := &corev1.Service{Name: name, Namespace: namespace}
		if err := r.Delete(ctx, svc); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete service %s/%s: %w", namespace, name, err)
		}
		return nil
	}
	containerPort := *app.Spec.ServiceSpec.Deployment.Port

	slog.DebugContext(ctx, "ensuring service", "namespace", namespace, "name", name, "containerPort", containerPort)

	labels := managedLabels(app)
	selector := map[string]string{labelApp: name}
	targetPort := intstr.FromString(applicationPortName)
	port := corev1ac.ServicePort().
		WithName(applicationPortName).
		WithProtocol(corev1.ProtocolTCP).
		WithPort(servicePort).
		WithTargetPort(targetPort)
	spec := corev1ac.ServiceSpec().
		WithType(corev1.ServiceTypeClusterIP).
		WithSelector(selector).
		WithPorts(port)
	svc := corev1ac.Service(name, namespace).
		WithLabels(labels).
		WithOwnerReferences(placementOwner(app)).
		WithSpec(spec)

	opts := managed.ApplyOptions()
	if err := r.Apply(ctx, svc, opts...); err != nil {
		return fmt.Errorf("apply service %s/%s: %w", namespace, name, err)
	}
	return nil
}

// containerResources takes a spec Validate accepted, so every quantity parses.
func containerResources(
	resources *locov1alpha1.ContainerResources,
	disk string,
) *corev1ac.ResourceRequirementsApplyConfiguration {
	quantities := corev1.ResourceList{
		corev1.ResourceCPU:              resource.MustParse(resources.CPU),
		corev1.ResourceMemory:           resource.MustParse(resources.Memory),
		corev1.ResourceEphemeralStorage: resource.MustParse(disk),
	}
	return corev1ac.ResourceRequirements().WithRequests(quantities).WithLimits(quantities)
}

func systemEnvVars(
	app *locov1alpha1.Placement,
	namespace string,
	telemetry TelemetryConfig,
	secretNames []string,
) []*corev1ac.EnvVarApplyConfiguration {
	publicDomain, internalDomain := "", ""
	if service := app.Spec.ServiceSpec; service != nil {
		internalDomain = getInternalDomain(app, namespace)
		if service.Routing != nil {
			publicDomain = service.Routing.HostName
		}
	}

	locoVars := []corev1.EnvVar{
		{Name: "LOCO_APP_NAME", Value: "placement-" + app.PlacementID()},
		{Name: "LOCO_RESOURCE_ID", Value: app.Spec.ResourceID},
		{Name: "LOCO_WORKSPACE_ID", Value: app.Spec.WorkspaceID},
		{Name: envDeploymentID, Value: app.Spec.DeploymentID},
		{Name: envRegion, Value: app.Spec.Region},
		{Name: "LOCO_ENVIRONMENT", Value: app.Spec.EnvironmentName},
		{Name: "LOCO_INTERNAL_DOMAIN", Value: internalDomain},
		{Name: "LOCO_PUBLIC_DOMAIN", Value: publicDomain},
	}
	otelVars := openTelemetryEnvVars(app, telemetry, secretNames)
	vars := slices.Concat(locoVars, otelVars)

	envVars := make([]*corev1ac.EnvVarApplyConfiguration, 0, len(vars))
	for _, v := range vars {
		envVar := corev1ac.EnvVar().WithName(v.Name).WithValue(v.Value)
		envVars = append(envVars, envVar)
	}
	return envVars
}

func plainEnvVars(
	env map[string]string,
	systemVars []*corev1ac.EnvVarApplyConfiguration,
) []*corev1ac.EnvVarApplyConfiguration {
	system := make(map[string]struct{}, len(systemVars))
	for _, systemVar := range systemVars {
		system[*systemVar.Name] = struct{}{}
	}
	names := slices.Sorted(maps.Keys(env))
	envVars := make([]*corev1ac.EnvVarApplyConfiguration, 0, len(names))
	for _, name := range names {
		if _, reserved := system[name]; reserved {
			continue
		}
		envVar := corev1ac.EnvVar().WithName(name).WithValue(env[name])
		envVars = append(envVars, envVar)
	}
	return envVars
}

func healthProbe(hc *locov1alpha1.HealthCheckSpec, port int32) *corev1ac.ProbeApplyConfiguration {
	probePort := intstr.FromInt32(port)
	httpGet := corev1ac.HTTPGetAction().WithPath(hc.Path).WithPort(probePort)
	return corev1ac.Probe().
		WithHTTPGet(httpGet).
		WithInitialDelaySeconds(hc.StartupGracePeriod).
		WithTimeoutSeconds(hc.Timeout).
		WithPeriodSeconds(hc.Interval).
		WithFailureThreshold(hc.FailThreshold)
}

// listeningProbePeriodSeconds sends traffic to a new replica within a second of its port opening.
const listeningProbePeriodSeconds = 1

func listeningProbe(port int32) *corev1ac.ProbeApplyConfiguration {
	probePort := intstr.FromInt32(port)
	return corev1ac.Probe().
		WithTCPSocket(corev1ac.TCPSocketAction().WithPort(probePort)).
		WithPeriodSeconds(listeningProbePeriodSeconds)
}

func desiredDeployment(
	app *locov1alpha1.Placement,
	namespace string,
	envSecret envSecretMount,
	telemetry TelemetryConfig,
	minReadySeconds int32,
	drainSeconds int32,
) *appsv1ac.DeploymentApplyConfiguration {
	name := locov1alpha1.PlacementName(app.Spec.ResourceID)
	service := app.Spec.ServiceSpec
	template := podTemplate(app, namespace, envSecret, telemetry, &service.Resources.ContainerResources,
		corev1.RestartPolicyAlways)
	listen(&template.Spec.Containers[0], service.Deployment)
	// A volume's service has no other replica to take traffic, so draining would only lengthen the gap.
	if service.Deployment.Port != nil && service.Volume == nil {
		drain := int64(drainSeconds)
		hook := corev1ac.LifecycleHandler().WithSleep(corev1ac.SleepAction().WithSeconds(drain))
		template.Spec.Containers[0].WithLifecycle(corev1ac.Lifecycle().WithPreStop(hook))
		template.Spec.WithTerminationGracePeriodSeconds(corev1.DefaultTerminationGracePeriodSeconds + drain)
	}

	selectorLabels := map[string]string{labelApp: name}
	selector := metav1ac.LabelSelector().WithMatchLabels(selectorLabels)
	deploymentSpec := appsv1ac.DeploymentSpec().
		WithSelector(selector).
		WithStrategy(deploymentStrategy(service)).
		WithMinReadySeconds(minReadySeconds).
		WithTemplate(template)

	if !app.Spec.ServiceSpec.Resources.Scalers.Enabled {
		deploymentSpec.WithReplicas(app.Spec.ServiceSpec.Resources.Replicas.Min)
	}

	labels := workloadLabels(app)
	return appsv1ac.Deployment(name, namespace).
		WithLabels(labels).
		WithOwnerReferences(placementOwner(app)).
		WithSpec(deploymentSpec)
}

// deploymentStrategy stops the old replica first for a service with a volume, which one pod mounts at a time.
func deploymentStrategy(service *locov1alpha1.ServiceSpec) *appsv1ac.DeploymentStrategyApplyConfiguration {
	if service.Volume != nil {
		return appsv1ac.DeploymentStrategy().WithType(appsv1.RecreateDeploymentStrategyType)
	}
	surge := intstr.FromString(strconv.Itoa(locov1alpha1.RolloutSurgePercent) + "%")
	// No old replica stops before a new one is available, so a rollout that never
	// becomes ready leaves the previous version serving at full capacity.
	unavailable := intstr.FromInt32(0)
	rollingUpdate := appsv1ac.RollingUpdateDeployment().WithMaxSurge(surge).WithMaxUnavailable(unavailable)
	return appsv1ac.DeploymentStrategy().
		WithType(appsv1.RollingUpdateDeploymentStrategyType).
		WithRollingUpdate(rollingUpdate)
}

// podTemplate is the pod every resource type runs: the container, its env and the pod's security.
func podTemplate(
	app *locov1alpha1.Placement,
	namespace string,
	envSecret envSecretMount,
	telemetry TelemetryConfig,
	size *locov1alpha1.ContainerResources,
	restartPolicy corev1.RestartPolicy,
) *corev1ac.PodTemplateSpecApplyConfiguration {
	name := locov1alpha1.PlacementName(app.Spec.ResourceID)
	resources := containerResources(size, app.Spec.Disk)
	workload := app.Spec.Container()

	systemVars := systemEnvVars(app, namespace, telemetry, envSecret.Names)
	plainVars := plainEnvVars(workload.Env, systemVars)
	envVars := slices.Concat(systemVars, plainVars)
	containerSecurity := containerSecurityContext()
	container := corev1ac.Container().
		WithName(name).
		WithImage(workload.Image).
		WithCommand(workload.Command...).
		WithArgs(workload.Args...).
		WithEnv(envVars...).
		WithResources(resources).
		WithSecurityContext(containerSecurity)
	podAnnotations := map[string]string{}
	if app.Spec.RestartedAt != "" {
		podAnnotations[locolabels.AnnotationRestartedAt] = app.Spec.RestartedAt
	}
	if envSecret.Mounted {
		secretRef := corev1ac.SecretEnvSource().WithName(envSecret.Name)
		envFrom := corev1ac.EnvFromSource().WithSecretRef(secretRef)
		container.WithEnvFrom(envFrom)
		podAnnotations[locolabels.AnnotationEnvSecretChecksum] = envSecret.Checksum
	}

	podLabels := workloadLabels(app)
	podLabels[labelAppKubernetesName] = name
	podLabels[managed.LabelComponent] = componentPlacement
	podSecurity := podSecurityContext()
	podSpec := corev1ac.PodSpec().
		WithHostUsers(false).
		WithServiceAccountName(name).
		WithAutomountServiceAccountToken(false).
		WithSecurityContext(podSecurity).
		WithRestartPolicy(restartPolicy).
		WithNodeSelector(platformNodes(workload.Platform)).
		WithContainers(container)
	template := corev1ac.PodTemplateSpec().
		WithLabels(podLabels).
		WithAnnotations(podAnnotations).
		WithSpec(podSpec)
	mountVolume(template, app.Spec.VolumeMount())
	return template
}

// platformNodes select the nodes that run a platform such as linux/amd64.
func platformNodes(platform string) map[string]string {
	return map[string]string{
		corev1.LabelOSStable:   "linux",
		corev1.LabelArchStable: strings.TrimPrefix(platform, "linux/"),
	}
}

// listen opens the service port and its probes. A service without a port is a worker that never
// listens, so it gets no probe and counts as ready once it has run for minReadySeconds.
func listen(container *corev1ac.ContainerApplyConfiguration, deployment *locov1alpha1.ServiceDeploymentSpec) {
	if deployment.Port == nil {
		return
	}
	containerPort := *deployment.Port
	port := corev1ac.ContainerPort().
		WithName(applicationPortName).
		WithContainerPort(containerPort).
		WithProtocol(corev1.ProtocolTCP)
	container.WithPorts(port)
	if hc := deployment.HealthCheck; hc != nil {
		livenessProbe := healthProbe(hc, containerPort)
		readinessProbe := healthProbe(hc, containerPort)
		container.WithLivenessProbe(livenessProbe).WithReadinessProbe(readinessProbe)
		return
	}
	// Without a health check a started process would count as ready before it
	// listens, receive traffic and let the rollout replace the old replicas.
	container.WithReadinessProbe(listeningProbe(containerPort))
}

// ensureDeployment ensures the Kubernetes deployment exists and is configured with the spec
// Returns the applied deployment as reported by the API server
func (r *PlacementReconciler) ensureDeployment(
	ctx context.Context,
	app *locov1alpha1.Placement,
	envSecret envSecretMount,
) (*appsv1ac.DeploymentApplyConfiguration, error) {
	dep := desiredDeployment(
		app,
		app.Namespace,
		envSecret,
		r.Telemetry,
		r.MinReadySeconds,
		r.DrainSeconds,
	)

	name := locov1alpha1.PlacementName(app.Spec.ResourceID)
	namespace := app.Namespace
	slog.DebugContext(ctx, "ensuring deployment", "namespace", namespace, "name", name)
	if app.Spec.ServiceSpec.Volume != nil {
		without, err := r.runsWithoutCrashLog(ctx, app)
		if err != nil {
			return nil, err
		}
		if !without {
			dep.Spec.Template.Spec.Containers[0].
				WithTerminationMessagePolicy(corev1.TerminationMessageFallbackToLogsOnError)
		}
	}

	var stoppedSets []appsv1.ReplicaSet
	var previous *appsv1.ReplicaSet
	kept := false
	if stopped := stoppedRevision(app); stopped != nil {
		var err error
		stoppedSets, previous, err = r.stoppedReplicaSets(ctx, namespace, name, app.Status.Rollout)
		if err != nil {
			return nil, err
		}
		if app.Spec.ServiceSpec.Volume != nil {
			// The failed version may have changed the data, so the one before it must not start on it.
			previous = nil
		}
		kept = keepsRunning(app, stopped, previous)
		if kept {
			app.Status.Rollout.Stopped = nil
			stoppedSets = nil
		} else {
			dep.Spec.WithPaused(true)
			stopped.Rollout = previous != nil
			if previous == nil {
				dep.Spec.WithReplicas(0)
			}
		}
	}

	opts := managed.ApplyOptions()
	if err := r.Apply(ctx, dep, opts...); err != nil {
		return nil, fmt.Errorf("apply deployment %s/%s: %w", namespace, name, err)
	}
	if kept {
		app.Status.Rollout.Available = rolloutAvailable(dep, app)
	}
	if previous == nil {
		return dep, r.scale(ctx, stoppedSets, 0)
	}
	if err := r.scale(ctx, stoppedSets, 0); err != nil {
		return nil, err
	}
	return dep, r.scale(ctx, []appsv1.ReplicaSet{*previous}, ptr.Deref(dep.Spec.Replicas, 0))
}

// runsWithoutCrashLog is whether the version to deploy already runs without the end of a failed container's log
// in its status. Adding it would stop the service to replace its one replica.
func (r *PlacementReconciler) runsWithoutCrashLog(ctx context.Context, app *locov1alpha1.Placement) (bool, error) {
	key := client.ObjectKey{Namespace: app.Namespace, Name: locov1alpha1.PlacementName(app.Spec.ResourceID)}
	dep := &appsv1.Deployment{}
	if err := r.Get(ctx, key, dep); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	container := dep.Spec.Template.Spec.Containers[0]
	running := slices.Contains(container.Env, corev1.EnvVar{Name: envDeploymentID, Value: app.Spec.DeploymentID})
	return running && container.TerminationMessagePolicy != corev1.TerminationMessageFallbackToLogsOnError, nil
}

// keepsRunning is whether a restart stop leaves the revision running: it became healthy once and
// nothing could take its place, so emptying it would take down what serves.
func keepsRunning(
	app *locov1alpha1.Placement,
	stopped *locov1alpha1.StoppedRevision,
	previous *appsv1.ReplicaSet,
) bool {
	return previous == nil && stopped.Reason == locov1alpha1.ProblemRestartsExhausted &&
		app.Status.Rollout.DeployedRevision == stopped.PlacementRevision
}

// deploymentReady is whether every desired replica is updated and counted, as ready or as available.
func deploymentReady(dep *appsv1ac.DeploymentApplyConfiguration, replicas int32, ready bool) bool {
	if dep.Status == nil {
		return false
	}
	generation := ptr.Deref(dep.Generation, 0)
	observed := ptr.Deref(dep.Status.ObservedGeneration, 0)
	updated := ptr.Deref(dep.Status.UpdatedReplicas, 0)
	counted := ptr.Deref(dep.Status.AvailableReplicas, 0)
	if ready {
		counted = ptr.Deref(dep.Status.ReadyReplicas, 0)
	}
	total := ptr.Deref(dep.Status.Replicas, 0)
	return generation > 0 && observed == generation && updated == replicas && counted == replicas && total == replicas
}

func setReadyReplicas(app *locov1alpha1.Placement) {
	app.Status.ReadyReplicas = readyReplicas(app.Status.Rollout.Replicas)
}

func readyReplicas(replicas []locov1alpha1.ReplicaStatus) int32 {
	var ready int32
	for _, replica := range replicas {
		if replica.Ready {
			ready++
		}
	}
	return ready
}

// ensureHTTPRoute ensures the HTTPRoute exists for traffic ingress (Envoy Gateway)
func (r *PlacementReconciler) ensureHTTPRoute(ctx context.Context, app *locov1alpha1.Placement) error {
	name := locov1alpha1.PlacementName(app.Spec.ResourceID)
	namespace := app.Namespace
	routeName := getRouteName(app)
	routing := app.Spec.ServiceSpec.Routing

	if routing == nil {
		objects := []client.Object{
			&v1Gateway.HTTPRoute{Name: routeName, Namespace: namespace},
			&egv1a1.BackendTrafficPolicy{Name: routeName, Namespace: namespace},
		}
		for _, obj := range objects {
			err := r.APIReader.Get(ctx, client.ObjectKeyFromObject(obj), obj)
			if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
				continue
			}
			if err != nil {
				return err
			}
			if !ownedByPlacement(app, obj) {
				continue
			}
			uid, version := obj.GetUID(), obj.GetResourceVersion()
			err = r.Delete(ctx, obj, client.Preconditions{UID: &uid, ResourceVersion: &version})
			if client.IgnoreNotFound(err) != nil {
				return fmt.Errorf("delete %T %s/%s: %w", obj, namespace, routeName, err)
			}
		}
		return nil
	}

	slog.DebugContext(ctx, "ensuring HTTPRoute", "namespace", namespace, "name", routeName)

	gatewayNamespace := v1Gateway.Namespace(r.LocoNamespace)
	gatewayName := v1Gateway.ObjectName(r.Gateway)
	parentRef := gatewayac.ParentReference().
		WithName(gatewayName).
		WithNamespace(gatewayNamespace)
	pathMatch := gatewayac.HTTPPathMatch().
		WithType(v1Gateway.PathMatchPathPrefix).
		WithValue(routing.PathPrefix)
	match := gatewayac.HTTPRouteMatch().WithPath(pathMatch)
	backendRef := gatewayac.HTTPBackendRef().
		WithKind("Service").
		WithName(v1Gateway.ObjectName(name)).
		WithPort(servicePort)
	rule := gatewayac.HTTPRouteRule().
		WithMatches(match).
		WithBackendRefs(backendRef)
	spec := gatewayac.HTTPRouteSpec().
		WithHostnames(v1Gateway.Hostname(routing.HostName)).
		WithParentRefs(parentRef).
		WithRules(rule)

	labels := managedLabels(app)
	route := gatewayac.HTTPRoute(routeName, namespace).
		WithLabels(labels).
		WithOwnerReferences(placementOwner(app)).
		WithSpec(spec)

	opts := managed.ApplyOptions()
	if err := r.Apply(ctx, route, opts...); err != nil {
		return fmt.Errorf("apply HTTPRoute %s/%s: %w", namespace, routeName, err)
	}
	return r.ensureTraceSampling(ctx, app)
}

// SetupWithManager sets up the controller with the Manager.
func (r *PlacementReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.Clock == nil {
		r.Clock = clock.RealClock{}
	}
	if err := indexPodPlacements(context.Background(), mgr.GetFieldIndexer()); err != nil {
		return err
	}
	if r.ObjectStore.Endpoint != "" {
		if err := mgr.Add(manager.RunnableFunc(r.ensureObjectStoreRoot)); err != nil {
			return fmt.Errorf("add the object store's root keys: %w", err)
		}
	}
	if err := r.setupEnvironmentController(mgr); err != nil {
		return err
	}
	placementChanged := predicate.Or[client.Object](
		predicate.GenerationChangedPredicate{},
		predicate.AnnotationChangedPredicate{},
	)
	hasType := func(resourceType string) predicate.Predicate {
		return predicate.NewPredicateFuncs(func(obj client.Object) bool {
			app := obj.(*locov1alpha1.Placement) //nolint:errcheck // The predicate takes Placements only.
			return app.Spec.Type == resourceType
		})
	}
	isBucket, isVolume := hasType(locov1alpha1.ResourceTypeBucket), hasType(locov1alpha1.ResourceTypeVolume)
	hasOwnQueue := predicate.Or(isBucket, isVolume)
	placementPredicates := builder.WithPredicates(placementChanged)
	placementHandler := handler.EnqueueRequestsFromMapFunc(placementForObject)
	// Gateways report attachment and acceptance in status. Only desired route changes need repair.
	routeChanged := predicate.Or(placementChanged, predicate.LabelChangedPredicate{})
	routePredicates := builder.WithPredicates(routeChanged)
	options := crcontroller.Options{MaxConcurrentReconciles: maxConcurrentReconciles}
	// An event's expiry says nothing new about its pod.
	podEventPredicates := builder.WithPredicates(predicate.Funcs{
		DeleteFunc: func(event.DeleteEvent) bool { return false },
	})

	envSecretHandler := handler.EnqueueRequestForOwner(
		mgr.GetScheme(),
		mgr.GetRESTMapper(),
		&locov1alpha1.Placement{},
		handler.OnlyControllerOwner(),
	)

	ignored := func(event.CreateEvent) bool { return false }
	restoreEnded := predicate.Funcs{CreateFunc: ignored, UpdateFunc: restoreMoved}
	volumeAppsHandler := handler.EnqueueRequestsFromMapFunc(r.placementsForVolume)

	controllerBuilder := ctrl.NewControllerManagedBy(mgr).
		For(&locov1alpha1.Placement{}, builder.WithPredicates(placementChanged, predicate.Not(hasOwnQueue))).
		Watches(&appsv1.Deployment{}, placementHandler).
		Watches(&batchv1.Job{}, placementHandler).
		Watches(&appsv1.ReplicaSet{}, placementHandler, placementPredicates).
		Watches(&autoscalingv2.HorizontalPodAutoscaler{}, placementHandler, placementPredicates).
		Watches(&corev1.Pod{}, r.podHandler(placementHandler)).
		Watches(&eventsv1.Event{}, handler.EnqueueRequestsFromMapFunc(r.placementForPodEvent), podEventPredicates).
		Watches(&corev1.Service{}, placementHandler).
		Watches(&v1Gateway.HTTPRoute{}, placementHandler, routePredicates).
		Watches(&corev1.Secret{}, envSecretHandler).
		Watches(&corev1.ServiceAccount{}, placementHandler).
		Watches(&networkingv1.NetworkPolicy{}, placementHandler).
		Watches(&locov1alpha1.Placement{}, volumeAppsHandler, builder.WithPredicates(isVolume, restoreEnded))
	if r.copiesPullSecret() {
		pullSecretHandler := handler.EnqueueRequestsFromMapFunc(r.placementsForPullSecret)
		pullSecretChanges := r.pullSecretChanged()
		pullSecretPredicates := builder.WithPredicates(pullSecretChanges)
		controllerBuilder = controllerBuilder.Watches(&corev1.Secret{}, pullSecretHandler, pullSecretPredicates)
	}
	err := controllerBuilder.
		WithOptions(options).
		Named("placement").
		Complete(r)
	if err != nil {
		return err
	}
	// Buckets and volumes have their own queues and workers, so a hung pool or many volumes never delay an
	// app's reconcile.
	err = ctrl.NewControllerManagedBy(mgr).
		For(&locov1alpha1.Placement{}, builder.WithPredicates(predicate.Or(placementChanged, restoreEnded), isVolume)).
		Watches(&corev1.PersistentVolumeClaim{}, placementHandler).
		WithOptions(crcontroller.Options{MaxConcurrentReconciles: volumeWorkers}).
		Named("volume-placement").
		Complete(r)
	if err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&locov1alpha1.Placement{}, builder.WithPredicates(placementChanged, isBucket)).
		WithOptions(crcontroller.Options{MaxConcurrentReconciles: bucketWorkers}).
		Named("bucket-placement").
		Complete(r)
}

func (r *PlacementReconciler) podHandler(base handler.EventHandler) handler.EventHandler {
	return handler.Funcs{
		CreateFunc:  base.Create,
		UpdateFunc:  base.Update,
		GenericFunc: base.Generic,
		DeleteFunc: func(
			ctx context.Context,
			e event.DeleteEvent,
			q workqueue.TypedRateLimitingInterface[reconcile.Request],
		) {
			r.podEventsMu.Lock()
			for _, request := range placementForObject(ctx, e.Object) {
				events := r.podEvents[request.NamespacedName]
				events = slices.DeleteFunc(events, func(recorded podEvent) bool {
					return recorded.uid == e.Object.GetUID()
				})
				if len(events) == 0 {
					delete(r.podEvents, request.NamespacedName)
				} else {
					r.podEvents[request.NamespacedName] = events
				}
			}
			r.podEventsMu.Unlock()
			if !e.DeleteStateUnknown {
				if pod, ok := e.Object.(*corev1.Pod); ok {
					for _, request := range placementForObject(ctx, pod) {
						r.recordDeletedPod(request.NamespacedName, pod, time.Now())
					}
				}
			}
			base.Delete(ctx, e, q)
		},
	}
}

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
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
	v1Gateway "sigs.k8s.io/gateway-api/apis/v1"
	gatewayac "sigs.k8s.io/gateway-api/applyconfiguration/apis/v1"

	"github.com/team-loco/loco/controller/internal/managed"
	"github.com/team-loco/loco/controller/internal/tracing"
	"github.com/team-loco/loco/internal/clip"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	labelApp                = "app"
	envRegion               = "LOCO_REGION"
	envDeploymentID         = "LOCO_DEPLOYMENT_ID"
	componentApplication    = "application"
	servicePort             = int32(80)
	applicationPortName     = "http"
	envSecretRequeue        = 5 * time.Second
	maxConcurrentReconciles = 4

	reconcileSpan       = "application.reconcile"
	finalizerSpan       = "application.finalizer"
	namespaceSpan       = "application.namespace"
	networkPoliciesSpan = "application.network_policies"
	pullSecretSpan      = "application.pull_secret"
	envSecretSpan       = "application.env_secret"
	serviceAccountSpan  = "application.service_account"
	deploymentSpan      = "application.deployment"
	replicasSpan        = "application.replicas"
	autoscalerSpan      = "application.autoscaler"
	serviceSpan         = "application.service"
	privateServiceSpan  = "application.private_service"
	gatewayPolicySpan   = "application.gateway_policy"
	routeSpan           = "application.route"
	statusSpan          = "application.status"
	resourceIDAttr      = "loco.resource.id"
	placementIDAttr     = "loco.placement.id"
	deploymentIDAttr    = "loco.deployment.id"
)

var (
	errEnvSecretPending   = errors.New("the staging env secret does not hold the referenced revision")
	errEnvSecretPlacement = errors.New("the staging env secret belongs to another placement")
)

// ApplicationReconciler reconciles an Application object
type ApplicationReconciler struct {
	podEventsMu sync.Mutex
	// Group by owner so rollout observation never scans unrelated applications.
	podEvents   map[types.NamespacedName][]podEvent
	deletedMu   sync.Mutex
	deletedPods map[types.NamespacedName]map[types.UID]deletedReplica
	client.Client
	APIReader client.Reader
	Scheme    *runtime.Scheme

	LocoNamespace            string
	PullSecretName           string
	RegistryTokenMode        bool
	Gateway                  string
	WorkspaceNamespacePrefix string
	Telemetry                TelemetryConfig
	// MinReadySeconds is how long a new replica must stay ready before the rollout
	// counts it and replaces an old one, so a replica that crashes soon after it
	// starts never displaces the version that is serving.
	MinReadySeconds int32
	// DrainSeconds keeps a terminating service listening while routing withdraws its endpoint.
	DrainSeconds int32
	// HealthyAfter is how long every current replica must go without a restart before the rollout is healthy.
	HealthyAfter time.Duration
	// Clock is the time cron schedules run against; SetupWithManager defaults it to the real clock.
	Clock clock.PassiveClock
}

// +kubebuilder:rbac:groups=infra.loco.io,resources=applications,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=infra.loco.io,resources=applications/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=infra.loco.io,resources=applications/finalizers,verbs=update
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

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
func (r *ApplicationReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	return tracing.Reconcile(ctx, reconcileSpan, req, func(ctx context.Context) (ctrl.Result, error) {
		return r.reconcile(ctx, req)
	})
}

func (r *ApplicationReconciler) reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	slog.DebugContext(ctx, "reconciling application", "namespace", req.Namespace, "name", req.Name)
	// Expire this owner's retained pods even if a read, validation or resource step exits early.
	r.deletedMu.Lock()
	r.pruneDeletedPods(req.NamespacedName, time.Now())
	r.deletedMu.Unlock()

	// The cache can lag a stop the previous reconcile recorded, and the objects applied follow it.
	app := &locov1alpha1.Application{}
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
		return ctrl.Result{}, fmt.Errorf("fetch application: %w", err)
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attribute.String(resourceIDAttr, app.Spec.ResourceID),
		attribute.String(placementIDAttr, app.PlacementID()),
		attribute.String(deploymentIDAttr, app.Spec.DeploymentID),
	)
	tracing.Link(ctx, app.Annotations[locov1alpha1.KeyTraceparent])

	if !app.DeletionTimestamp.IsZero() {
		return r.handleDeletion(ctx, app)
	}

	// validate early to prevent nil panics. Same validator the API runs before dispatching
	// a deploy, so this only fires for Applications written directly against the cluster.
	if err := app.Spec.Validate(); err != nil {
		// Terminal validation errors have no automatic retry to expire these diagnostic copies.
		r.deletedMu.Lock()
		delete(r.deletedPods, req.NamespacedName)
		r.deletedMu.Unlock()
		original := app.DeepCopy()
		message := fmt.Sprintf("validation failed: %v", err)
		observePlacementRevision(app)
		setApplicationProblem(app, locov1alpha1.ProblemConfigError, message)
		wrapped := fmt.Errorf("invalid application spec: %w", err)
		statusErr := r.patchStatus(ctx, app, original)
		joined := errors.Join(wrapped, statusErr)
		return ctrl.Result{}, reconcile.TerminalError(joined)
	}

	if err := tracing.Step(ctx, finalizerSpan, func(ctx context.Context) error {
		return r.ensureFinalizer(ctx, app)
	}); err != nil {
		return ctrl.Result{}, err
	}

	original := app.DeepCopy()
	observePlacementRevision(app)
	result, err := r.reconcileWorkload(ctx, app, original)
	if err != nil {
		message := fmt.Sprintf("failed to %v", err)
		setApplicationProblem(app, locov1alpha1.ProblemReconcileFailed, message)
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

// reconcileWorkload runs the steps every resource type shares, then the type's own; original is the
// status last written, which the cron path moves forward with each write it commits.
func (r *ApplicationReconciler) reconcileWorkload(
	ctx context.Context,
	app *locov1alpha1.Application,
	original *locov1alpha1.Application,
) (ctrl.Result, error) {
	envSecret, wait, err := r.preparePods(ctx, app)
	if err != nil || !wait.IsZero() {
		return wait, err
	}
	if app.Spec.Type == locov1alpha1.ResourceTypeCron {
		return r.reconcileCron(ctx, app, original, envSecret)
	}
	return r.reconcileService(ctx, app, envSecret)
}

// preparePods ensures what a pod of any type needs; a non-zero result asks the caller to wait.
func (r *ApplicationReconciler) preparePods(
	ctx context.Context,
	app *locov1alpha1.Application,
) (envSecretMount, ctrl.Result, error) {
	if err := r.ensureEnvironment(ctx, app); err != nil {
		return envSecretMount{}, ctrl.Result{}, err
	}

	err := tracing.Wait(ctx, pullSecretSpan, errRegistryPullSecretPending, func(ctx context.Context) error {
		return r.ensureWorkspacePullSecret(ctx, app)
	})
	if errors.Is(err, errRegistryPullSecretPending) {
		slog.DebugContext(ctx, "waiting for the registry pull secret", "error", err)
		return envSecretMount{}, ctrl.Result{RequeueAfter: registryPullSecretRequeue}, nil
	}
	if err != nil {
		return envSecretMount{}, ctrl.Result{}, fmt.Errorf("ensure workspace pull secret: %w", err)
	}

	var envSecret envSecretMount
	err = tracing.Wait(ctx, envSecretSpan, errEnvSecretPending, func(ctx context.Context) (err error) {
		envSecret, err = r.ensureEnvSecret(ctx, app)
		return err
	})
	if errors.Is(err, errEnvSecretPending) {
		slog.DebugContext(ctx, "waiting for environment secrets", "resource", app.Name)
		return envSecretMount{}, ctrl.Result{RequeueAfter: envSecretRequeue}, nil
	}
	if err != nil {
		return envSecretMount{}, ctrl.Result{}, fmt.Errorf("ensure secrets: %w", err)
	}

	err = tracing.Step(ctx, serviceAccountSpan, func(ctx context.Context) error {
		return r.ensureServiceAccount(ctx, app)
	})
	if err != nil {
		return envSecretMount{}, ctrl.Result{}, fmt.Errorf("ensure service account: %w", err)
	}
	return envSecret, ctrl.Result{}, nil
}

func (r *ApplicationReconciler) reconcileService(
	ctx context.Context,
	app *locov1alpha1.Application,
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

	if next.at.IsZero() {
		trace.SpanFromContext(ctx).SetAttributes(attribute.String("loco.reconcile.reason", "watch"))
		return ctrl.Result{}, nil
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attribute.String("loco.reconcile.reason", next.reason),
		attribute.String("loco.reconcile.next_at", next.at.Format(time.RFC3339Nano)),
	)
	return ctrl.Result{RequeueAfter: max(time.Until(next.at), time.Nanosecond)}, nil
}

func observePlacementRevision(app *locov1alpha1.Application) {
	revision, ok := app.PlacementRevision()
	if !ok {
		return
	}
	app.Status.ObservedPlacementRevision = revision
	app.Status.ObservedDeploymentID = app.Spec.DeploymentID
}

func setApplicationProblem(app *locov1alpha1.Application, reason locov1alpha1.ProblemReason, detail string) {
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

func (r *ApplicationReconciler) patchStatus(
	ctx context.Context,
	app *locov1alpha1.Application,
	original *locov1alpha1.Application,
) error {
	if equality.Semantic.DeepEqual(original.Status, app.Status) {
		return nil
	}
	// A cached copy can predate our own last status write; the lock makes that patch conflict instead of restamping it.
	patch := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})
	if err := r.Status().Patch(ctx, app, patch); err != nil {
		return fmt.Errorf("patch application status: %w", err)
	}
	logRolloutChange(ctx, original, app)
	return nil
}

func logRolloutChange(ctx context.Context, original, app *locov1alpha1.Application) {
	current, previous := app.Status.Rollout, original.Status.Rollout
	if current == nil {
		return
	}
	attrs := rolloutLogAttributes(current)
	if previous != nil && equality.Semantic.DeepEqual(attrs, rolloutLogAttributes(previous)) {
		return
	}
	attrs = append(attrs, "resource", app.Spec.ResourceID, "placement", app.PlacementID())
	slog.InfoContext(ctx, "application rollout changed", attrs...)
}

func rolloutLogAttributes(rollout *locov1alpha1.RolloutStatus) []any {
	attrs := []any{"available", rollout.Available, "healthy", rollout.Healthy,
		"proven_revision", rollout.ProvenRevision, "stopped", rollout.Stopped != nil}
	if rollout.Problem != nil {
		attrs = append(attrs, "reason", string(rollout.Problem.Reason), "detail", rollout.Problem.Detail)
	}
	return attrs
}

func (r *ApplicationReconciler) ensureFinalizer(ctx context.Context, app *locov1alpha1.Application) error {
	if controllerutil.ContainsFinalizer(app, locov1alpha1.FinalizerAppResourcesCleanup) {
		return nil
	}
	original := app.DeepCopy()
	controllerutil.AddFinalizer(app, locov1alpha1.FinalizerAppResourcesCleanup)
	patch := client.MergeFrom(original)
	if err := r.Patch(ctx, app, patch); err != nil {
		return fmt.Errorf("add finalizer: %w", err)
	}
	slog.DebugContext(ctx, "added finalizer", "finalizer", locov1alpha1.FinalizerAppResourcesCleanup)
	return nil
}

// handleDeletion deletes the app's own objects and removes its finalizer. Shared workspace
// infrastructure stays until workspace teardown so cleanup cannot race with another app's creation.
func (r *ApplicationReconciler) handleDeletion(
	ctx context.Context,
	app *locov1alpha1.Application,
) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(app, locov1alpha1.FinalizerAppResourcesCleanup) {
		return ctrl.Result{}, nil
	}

	if app.Spec.Type == locov1alpha1.ResourceTypeCron {
		gone, err := r.finishCronJobs(ctx, app)
		if err != nil || !gone {
			return ctrl.Result{RequeueAfter: cronDeletionRequeue}, err
		}
	}

	if err := r.deleteAppObjects(ctx, app); err != nil {
		return ctrl.Result{}, err
	}

	original := app.DeepCopy()
	controllerutil.RemoveFinalizer(app, locov1alpha1.FinalizerAppResourcesCleanup)
	patch := client.MergeFrom(original)
	if err := r.Patch(ctx, app, patch); err != nil {
		return ctrl.Result{}, fmt.Errorf("remove finalizer: %w", err)
	}
	slog.InfoContext(ctx, "removed finalizer", "finalizer", locov1alpha1.FinalizerAppResourcesCleanup)

	return ctrl.Result{}, nil
}

func (r *ApplicationReconciler) deleteAppObjects(ctx context.Context, app *locov1alpha1.Application) error {
	if err := r.prunePrivateServices(ctx, app, ""); err != nil {
		return err
	}
	name := locov1alpha1.WorkloadName(app.Spec.ResourceID)
	namespace := r.environmentNamespace(app)
	routeName := getRouteName(app)
	gatewayPolicyName := getGatewayPolicyName(app)
	envSecretName := getEnvSecretName(app)

	objects := []client.Object{
		&v1Gateway.HTTPRoute{Name: routeName, Namespace: namespace},
		&egv1a1.BackendTrafficPolicy{Name: routeName, Namespace: namespace},
		&networkingv1.NetworkPolicy{Name: gatewayPolicyName, Namespace: namespace},
		&corev1.Service{Name: name, Namespace: namespace},
		&autoscalingv2.HorizontalPodAutoscaler{Name: name, Namespace: namespace},
		&appsv1.Deployment{Name: name, Namespace: namespace},
		&corev1.ServiceAccount{Name: name, Namespace: namespace},
		&corev1.Secret{Name: envSecretName, Namespace: namespace},
	}
	for _, obj := range objects {
		if err := r.deleteOwnedObject(ctx, app, obj); err != nil {
			return fmt.Errorf("delete %T %s/%s: %w", obj, namespace, obj.GetName(), err)
		}
	}
	slog.InfoContext(ctx, "app objects deleted", "namespace", namespace, "name", name)
	return nil
}

// deleteOwnedObject deletes obj only while app owns it: another placement of the same resource and
// environment writes objects under the same names.
func (r *ApplicationReconciler) deleteOwnedObject(
	ctx context.Context,
	app *locov1alpha1.Application,
	obj client.Object,
) error {
	err := r.APIReader.Get(ctx, client.ObjectKeyFromObject(obj), obj)
	if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !ownedByApp(app, obj) {
		return nil
	}
	uid, version := obj.GetUID(), obj.GetResourceVersion()
	err = r.Delete(ctx, obj, client.Preconditions{UID: &uid, ResourceVersion: &version})
	return client.IgnoreNotFound(err)
}

// ownedByApp reports whether the controller wrote obj for app.
func ownedByApp(app *locov1alpha1.Application, obj client.Object) bool {
	if obj.GetLabels()[locolabels.LabelManagedBy] != locolabels.ControllerManagedBy {
		return false
	}
	annotations := obj.GetAnnotations()
	return annotations[locolabels.AnnotationApplicationNamespace] == app.Namespace &&
		annotations[locolabels.AnnotationApplicationName] == app.Name
}

func (r *ApplicationReconciler) environmentNamespace(app *locov1alpha1.Application) string {
	return locov1alpha1.EnvironmentNamespace(r.WorkspaceNamespacePrefix, app.Spec.EnvironmentID)
}

func getEnvSecretName(app *locov1alpha1.Application) string {
	return fmt.Sprintf("%s-env", locov1alpha1.WorkloadName(app.Spec.ResourceID))
}

func getRouteName(app *locov1alpha1.Application) string {
	return fmt.Sprintf("%s-route", locov1alpha1.WorkloadName(app.Spec.ResourceID))
}

func getGatewayPolicyName(app *locov1alpha1.Application) string {
	return fmt.Sprintf("%s-gateway", locov1alpha1.WorkloadName(app.Spec.ResourceID))
}

func getInternalDomain(app *locov1alpha1.Application, namespace string) string {
	return fmt.Sprintf("%s.%s.svc.cluster.local", locov1alpha1.WorkloadName(app.Spec.ResourceID), namespace)
}

func managedLabels(app *locov1alpha1.Application) map[string]string {
	name := locov1alpha1.WorkloadName(app.Spec.ResourceID)
	return map[string]string{
		labelApp:                  name,
		locolabels.LabelManagedBy: locolabels.ControllerManagedBy,
	}
}

func workloadLabels(app *locov1alpha1.Application) map[string]string {
	labels := managedLabels(app)
	labels[locolabels.LabelOrganizationID] = app.Spec.OrganizationID
	labels[locolabels.LabelWorkspaceID] = app.Spec.WorkspaceID
	labels[locolabels.LabelResourceID] = app.Spec.ResourceID
	labels[locolabels.LabelEnvironmentID] = app.Spec.EnvironmentID
	return labels
}

func ownerAnnotations(app *locov1alpha1.Application) map[string]string {
	return map[string]string{
		locolabels.AnnotationApplicationNamespace: app.Namespace,
		locolabels.AnnotationApplicationName:      app.Name,
	}
}

type envSecretMount struct {
	Mounted  bool
	Name     string
	Checksum string
	Names    []string
}

// ensureEnvSecret copies the staging Secret the Application references into the app namespace.
func (r *ApplicationReconciler) ensureEnvSecret(
	ctx context.Context,
	app *locov1alpha1.Application,
) (envSecretMount, error) {
	namespace := r.environmentNamespace(app)
	ref := app.Spec.Container().EnvSecretRef
	if app.Spec.Type == locov1alpha1.ResourceTypeCron {
		if ref == nil {
			return envSecretMount{}, nil
		}
		return r.copyEnvSecret(ctx, app, ref, cronEnvSecretName(app, ref.Revision))
	}
	envSecretName := getEnvSecretName(app)
	if ref == nil {
		stale := &corev1.Secret{Name: envSecretName, Namespace: namespace}
		if err := r.Delete(ctx, stale); err != nil && !apierrors.IsNotFound(err) {
			return envSecretMount{}, fmt.Errorf("delete env secret %s/%s: %w", namespace, envSecretName, err)
		}
		return envSecretMount{}, nil
	}
	return r.copyEnvSecret(ctx, app, ref, envSecretName)
}

// copyEnvSecret copies the staged Secret ref names into the app namespace as envSecretName.
func (r *ApplicationReconciler) copyEnvSecret(
	ctx context.Context,
	app *locov1alpha1.Application,
	ref *locov1alpha1.EnvSecretRef,
	envSecretName string,
) (envSecretMount, error) {
	namespace := r.environmentNamespace(app)
	slog.DebugContext(ctx, "ensuring env secret", "namespace", namespace, "name", envSecretName)

	staged := &corev1.Secret{}
	stagedKey := client.ObjectKey{Namespace: app.Namespace, Name: ref.Name}
	err := r.APIReader.Get(ctx, stagedKey, staged)
	if apierrors.IsNotFound(err) {
		return envSecretMount{}, errEnvSecretPending
	}
	if err != nil {
		return envSecretMount{}, fmt.Errorf("get staged env secret %s: %w", stagedKey, err)
	}
	placementID := app.PlacementID()
	if placementID == "" || staged.Labels[locov1alpha1.KeyPlacementID] != placementID {
		return envSecretMount{}, fmt.Errorf(
			"%w: %s, application placement %q", errEnvSecretPlacement, stagedKey, placementID)
	}
	revision, ok := locov1alpha1.EnvSecretRevision(staged.Labels)
	if !ok || revision != ref.Revision {
		return envSecretMount{}, errEnvSecretPending
	}

	labels := managedLabels(app)
	annotations := ownerAnnotations(app)
	envSecret := corev1ac.Secret(envSecretName, namespace).
		WithLabels(labels).
		WithAnnotations(annotations).
		WithType(corev1.SecretTypeOpaque).
		WithData(staged.Data)

	opts := managed.ApplyOptions()
	if err := r.Apply(ctx, envSecret, opts...); err != nil {
		return envSecretMount{}, fmt.Errorf("apply env secret %s/%s: %w", namespace, envSecretName, err)
	}
	names := slices.Sorted(maps.Keys(staged.Data))
	checksum := envChecksum(staged.Data, names)
	return envSecretMount{Mounted: true, Name: envSecretName, Checksum: checksum, Names: names}, nil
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
func (r *ApplicationReconciler) ensureServiceAccount(ctx context.Context, app *locov1alpha1.Application) error {
	name := locov1alpha1.WorkloadName(app.Spec.ResourceID)
	namespace := r.environmentNamespace(app)

	slog.DebugContext(ctx, "ensuring service account", "namespace", namespace, "name", name)

	labels := managedLabels(app)
	annotations := ownerAnnotations(app)
	sa := corev1ac.ServiceAccount(name, namespace).
		WithLabels(labels).
		WithAnnotations(annotations).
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
func (r *ApplicationReconciler) ensureService(ctx context.Context, app *locov1alpha1.Application) error {
	name := locov1alpha1.WorkloadName(app.Spec.ResourceID)
	namespace := r.environmentNamespace(app)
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
	annotations := ownerAnnotations(app)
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
		WithAnnotations(annotations).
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
	app *locov1alpha1.Application,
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
		{Name: "LOCO_APP_NAME", Value: app.Name},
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

func listeningProbe(port int32) *corev1ac.ProbeApplyConfiguration {
	probePort := intstr.FromInt32(port)
	return corev1ac.Probe().WithTCPSocket(corev1ac.TCPSocketAction().WithPort(probePort))
}

func desiredDeployment(
	app *locov1alpha1.Application,
	namespace string,
	envSecret envSecretMount,
	telemetry TelemetryConfig,
	minReadySeconds int32,
	drainSeconds int32,
) *appsv1ac.DeploymentApplyConfiguration {
	name := locov1alpha1.WorkloadName(app.Spec.ResourceID)
	service := app.Spec.ServiceSpec
	template := podTemplate(app, namespace, envSecret, telemetry, &service.Resources.ContainerResources,
		corev1.RestartPolicyAlways)
	listen(&template.Spec.Containers[0], service.Deployment)
	if service.Deployment.Port != nil {
		drain := int64(drainSeconds)
		hook := corev1ac.LifecycleHandler().WithSleep(corev1ac.SleepAction().WithSeconds(drain))
		template.Spec.Containers[0].WithLifecycle(corev1ac.Lifecycle().WithPreStop(hook))
		template.Spec.WithTerminationGracePeriodSeconds(corev1.DefaultTerminationGracePeriodSeconds + drain)
	}

	selectorLabels := map[string]string{labelApp: name}
	selector := metav1ac.LabelSelector().WithMatchLabels(selectorLabels)
	surge := intstr.FromString(strconv.Itoa(locov1alpha1.RolloutSurgePercent) + "%")
	// No old replica stops before a new one is available, so a rollout that never
	// becomes ready leaves the previous version serving at full capacity.
	unavailable := intstr.FromInt32(0)
	rollingUpdate := appsv1ac.RollingUpdateDeployment().WithMaxSurge(surge).WithMaxUnavailable(unavailable)
	strategy := appsv1ac.DeploymentStrategy().
		WithType(appsv1.RollingUpdateDeploymentStrategyType).
		WithRollingUpdate(rollingUpdate)
	deploymentSpec := appsv1ac.DeploymentSpec().
		WithSelector(selector).
		WithStrategy(strategy).
		WithMinReadySeconds(minReadySeconds).
		WithTemplate(template)

	if !app.Spec.ServiceSpec.Resources.Scalers.Enabled {
		deploymentSpec.WithReplicas(app.Spec.ServiceSpec.Resources.Replicas.Min)
	}

	labels := workloadLabels(app)
	annotations := ownerAnnotations(app)
	return appsv1ac.Deployment(name, namespace).
		WithLabels(labels).
		WithAnnotations(annotations).
		WithSpec(deploymentSpec)
}

// podTemplate is the pod every resource type runs: the container, its env and the pod's security.
func podTemplate(
	app *locov1alpha1.Application,
	namespace string,
	envSecret envSecretMount,
	telemetry TelemetryConfig,
	size *locov1alpha1.ContainerResources,
	restartPolicy corev1.RestartPolicy,
) *corev1ac.PodTemplateSpecApplyConfiguration {
	name := locov1alpha1.WorkloadName(app.Spec.ResourceID)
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
	podAnnotations := ownerAnnotations(app)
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
	podLabels[managed.LabelComponent] = componentApplication
	podSecurity := podSecurityContext()
	podSpec := corev1ac.PodSpec().
		WithHostUsers(false).
		WithServiceAccountName(name).
		WithAutomountServiceAccountToken(false).
		WithSecurityContext(podSecurity).
		WithRestartPolicy(restartPolicy).
		WithNodeSelector(map[string]string{
			corev1.LabelOSStable:   "linux",
			corev1.LabelArchStable: strings.TrimPrefix(workload.Platform, "linux/"),
		}).
		WithContainers(container)
	return corev1ac.PodTemplateSpec().
		WithLabels(podLabels).
		WithAnnotations(podAnnotations).
		WithSpec(podSpec)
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
func (r *ApplicationReconciler) ensureDeployment(
	ctx context.Context,
	app *locov1alpha1.Application,
	envSecret envSecretMount,
) (*appsv1ac.DeploymentApplyConfiguration, error) {
	dep := desiredDeployment(
		app,
		r.environmentNamespace(app),
		envSecret,
		r.Telemetry,
		r.MinReadySeconds,
		r.DrainSeconds,
	)

	name := locov1alpha1.WorkloadName(app.Spec.ResourceID)
	namespace := r.environmentNamespace(app)
	slog.DebugContext(ctx, "ensuring deployment", "namespace", namespace, "name", name)

	var stoppedSets []appsv1.ReplicaSet
	var previous *appsv1.ReplicaSet
	kept := false
	if stopped := stoppedRevision(app); stopped != nil {
		var err error
		proven := app.Status.Rollout.ProvenRevision
		stoppedSets, previous, err = r.stoppedReplicaSets(ctx, namespace, name, stopped, proven)
		if err != nil {
			return nil, err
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

// keepsRunning is whether a restart stop leaves the revision running: it became healthy once and
// nothing could take its place, so emptying it would take down what serves.
func keepsRunning(
	app *locov1alpha1.Application,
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

func setReadyReplicas(app *locov1alpha1.Application) {
	app.Status.ReadyReplicas = 0
	for _, replica := range app.Status.Rollout.Replicas {
		if replica.Ready {
			app.Status.ReadyReplicas++
		}
	}
}

// ensureHTTPRoute ensures the HTTPRoute exists for traffic ingress (Envoy Gateway)
func (r *ApplicationReconciler) ensureHTTPRoute(ctx context.Context, app *locov1alpha1.Application) error {
	name := locov1alpha1.WorkloadName(app.Spec.ResourceID)
	namespace := r.environmentNamespace(app)
	routeName := getRouteName(app)
	routing := app.Spec.ServiceSpec.Routing

	if routing == nil {
		route := &v1Gateway.HTTPRoute{Name: routeName, Namespace: namespace}
		if err := r.deleteOwnedObject(ctx, app, route); err != nil {
			return fmt.Errorf("delete HTTPRoute %s/%s: %w", namespace, routeName, err)
		}
		policy := &egv1a1.BackendTrafficPolicy{Name: routeName, Namespace: namespace}
		if err := r.deleteOwnedObject(ctx, app, policy); err != nil {
			return fmt.Errorf("delete BackendTrafficPolicy %s/%s: %w", namespace, routeName, err)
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
	annotations := ownerAnnotations(app)
	route := gatewayac.HTTPRoute(routeName, namespace).
		WithLabels(labels).
		WithAnnotations(annotations).
		WithSpec(spec)

	opts := managed.ApplyOptions()
	if err := r.Apply(ctx, route, opts...); err != nil {
		return fmt.Errorf("apply HTTPRoute %s/%s: %w", namespace, routeName, err)
	}
	return r.ensureTraceSampling(ctx, app)
}

// SetupWithManager sets up the controller with the Manager.
func (r *ApplicationReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.Clock == nil {
		r.Clock = clock.RealClock{}
	}
	if err := r.setupEnvironmentController(mgr); err != nil {
		return err
	}
	podEvents := make(chan event.GenericEvent)
	if err := r.watchWorkspacePodEvents(mgr, podEvents); err != nil {
		return err
	}
	applicationChanged := predicate.Or[client.Object](
		predicate.GenerationChangedPredicate{},
		predicate.AnnotationChangedPredicate{},
	)
	applicationPredicates := builder.WithPredicates(applicationChanged)
	applicationHandler := handler.EnqueueRequestsFromMapFunc(applicationForObject)
	// Gateways report attachment and acceptance in status. Only desired route changes need repair.
	routeChanged := predicate.Or(applicationChanged, predicate.LabelChangedPredicate{})
	routePredicates := builder.WithPredicates(routeChanged)
	options := crcontroller.Options{MaxConcurrentReconciles: maxConcurrentReconciles}

	envSecretHandler := handler.EnqueueRequestForOwner(
		mgr.GetScheme(),
		mgr.GetRESTMapper(),
		&locov1alpha1.Application{},
		handler.OnlyControllerOwner(),
	)

	controllerBuilder := ctrl.NewControllerManagedBy(mgr).
		For(&locov1alpha1.Application{}, applicationPredicates).
		Watches(&appsv1.Deployment{}, applicationHandler).
		Watches(&batchv1.Job{}, applicationHandler).
		Watches(&appsv1.ReplicaSet{}, applicationHandler, applicationPredicates).
		Watches(&autoscalingv2.HorizontalPodAutoscaler{}, applicationHandler, applicationPredicates).
		Watches(&corev1.Pod{}, r.podHandler(applicationHandler)).
		WatchesRawSource(source.Channel(podEvents, handler.EnqueueRequestsFromMapFunc(r.applicationForPodEvent))).
		Watches(&corev1.Service{}, applicationHandler).
		Watches(&v1Gateway.HTTPRoute{}, applicationHandler, routePredicates).
		Watches(&corev1.Secret{}, envSecretHandler).
		Watches(&corev1.ServiceAccount{}, applicationHandler).
		Watches(&networkingv1.NetworkPolicy{}, applicationHandler)
	if r.copiesPullSecret() {
		pullSecretHandler := handler.EnqueueRequestsFromMapFunc(r.applicationsForPullSecret)
		pullSecretChanges := r.pullSecretChanged()
		pullSecretPredicates := builder.WithPredicates(pullSecretChanges)
		controllerBuilder = controllerBuilder.Watches(&corev1.Secret{}, pullSecretHandler, pullSecretPredicates)
	}
	return controllerBuilder.
		WithOptions(options).
		Named("application").
		Complete(r)
}

func (r *ApplicationReconciler) podHandler(base handler.EventHandler) handler.EventHandler {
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
			for _, request := range applicationForObject(ctx, e.Object) {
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
					for _, request := range applicationForObject(ctx, pod) {
						r.recordDeletedPod(request.NamespacedName, pod, time.Now())
					}
				}
			}
			base.Delete(ctx, e, q)
		},
	}
}

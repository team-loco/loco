package controller

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"time"

	egv1a1 "github.com/envoyproxy/gateway/api/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	metav1ac "k8s.io/client-go/applyconfigurations/meta/v1"
	networkingv1ac "k8s.io/client-go/applyconfigurations/networking/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	v1Gateway "sigs.k8s.io/gateway-api/apis/v1"
	gatewayac "sigs.k8s.io/gateway-api/applyconfiguration/apis/v1"

	"github.com/team-loco/loco/controller/internal/managed"
	"github.com/team-loco/loco/controller/internal/rustfs"
	"github.com/team-loco/loco/controller/internal/tracing"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	bucketPort          = int32(9000)
	bucketUser          = int64(10001)
	bucketVolume        = "data"
	bucketDataPath      = "/data"
	bucketReadyPath     = "/health/ready"
	bucketLivePath      = "/health"
	bucketRootAccessKey = "RUSTFS_ACCESS_KEY"
	bucketRootSecretKey = "RUSTFS_SECRET_KEY"
	// The root access key is 20 characters and the secret 40, the longest S3 servers accept.
	bucketRootAccessBytes = 10
	bucketRootSecretBytes = 20
	// gatewayHTTPSPort is the port of the gateway's HTTPS listeners; buckets never take plain HTTP.
	gatewayHTTPSPort  = v1Gateway.PortNumber(443)
	bucketInitRequeue = 5 * time.Second
	bucketResync      = 10 * time.Minute
	bucketHTTPTimeout = 30 * time.Second

	bucketRootSecretSpan = "placement.bucket.root_secret"
	bucketServerSpan     = "placement.bucket.server"
	bucketBootstrapSpan  = "placement.bucket.bootstrap"
)

var bucketHTTP = &http.Client{Timeout: bucketHTTPTimeout}

// reconcileBucket runs one bucket's server, routes its hostname to it and makes the server hold the
// bucket, the application keys and the expiry rules the spec names.
func (r *PlacementReconciler) reconcileBucket(ctx context.Context, app *locov1alpha1.Placement) (ctrl.Result, error) {
	if err := r.ensureEnvironment(ctx, app); err != nil {
		return ctrl.Result{}, err
	}
	now := r.Clock.Now()
	wasHealthy := app.Status.Rollout != nil && app.Status.Rollout.Healthy
	var pairs []locov1alpha1.BucketKeyPair
	err := tracing.Wait(ctx, envSecretSpan, errEnvSecretPending, func(ctx context.Context) (err error) {
		pairs, err = r.bucketKeyPairs(ctx, app, now)
		return err
	})
	if errors.Is(err, errEnvSecretPending) {
		return ctrl.Result{RequeueAfter: envSecretRequeue}, nil
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("read bucket keys: %w", err)
	}

	var root *corev1.Secret
	err = tracing.Step(ctx, bucketRootSecretSpan, func(ctx context.Context) (err error) {
		root, err = r.ensureBucketRootSecret(ctx, app)
		return err
	})
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("ensure bucket root credentials: %w", err)
	}
	err = tracing.Step(ctx, bucketServerSpan, func(ctx context.Context) error {
		return r.ensureBucketServer(ctx, app)
	})
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("ensure bucket server: %w", err)
	}

	ready, err := r.observeBucketPod(ctx, app, now)
	if err != nil || !ready {
		return ctrl.Result{RequeueAfter: bucketInitRequeue}, err
	}

	server := rustfs.New(r.BucketServer(app), app.Spec.Region,
		string(root.Data[bucketRootAccessKey]), string(root.Data[bucketRootSecretKey]), bucketHTTP)
	var expiry time.Time
	if err := tracing.Step(ctx, bucketBootstrapSpan, func(ctx context.Context) (err error) {
		expiry, err = bootstrapBucket(ctx, server, app.Spec.BucketSpec, pairs)
		return err
	}); err != nil {
		return ctrl.Result{}, fmt.Errorf("set up bucket: %w", err)
	}
	markBucketReady(app, wasHealthy, now)
	next := bucketResync
	if !expiry.IsZero() {
		next = min(next, max(expiry.Sub(now), time.Nanosecond))
	}
	return ctrl.Result{RequeueAfter: next}, nil
}

// bucketServiceURL is the address of a bucket's server inside the cluster.
func bucketServiceURL(app *locov1alpha1.Placement) string {
	return fmt.Sprintf("http://%s.%s.svc:%d", locov1alpha1.PlacementName(app.Spec.ResourceID), app.Namespace,
		servicePort)
}

func (r *PlacementReconciler) bucketKeyPairs(
	ctx context.Context,
	app *locov1alpha1.Placement,
	now time.Time,
) ([]locov1alpha1.BucketKeyPair, error) {
	if app.Spec.EnvSecretRef == nil {
		return nil, nil
	}
	staged, err := r.stagedEnvSecret(ctx, app)
	if err != nil {
		return nil, err
	}
	return locov1alpha1.BucketKeyPairs(staged.Data, now)
}

func bucketRootSecretName(app *locov1alpha1.Placement) string {
	return locov1alpha1.PlacementName(app.Spec.ResourceID) + "-root"
}

// ensureBucketRootSecret creates the server's root credentials once; they stay for the bucket's life.
func (r *PlacementReconciler) ensureBucketRootSecret(
	ctx context.Context,
	app *locov1alpha1.Placement,
) (*corev1.Secret, error) {
	key := client.ObjectKey{Namespace: app.Namespace, Name: bucketRootSecretName(app)}
	secret := &corev1.Secret{}
	err := r.APIReader.Get(ctx, key, secret)
	if !apierrors.IsNotFound(err) {
		return secret, err
	}
	accessKey, err := randomHex(bucketRootAccessBytes)
	if err != nil {
		return nil, err
	}
	secretKey, err := randomHex(bucketRootSecretBytes)
	if err != nil {
		return nil, err
	}
	secret = &corev1.Secret{
		Name: key.Name, Namespace: key.Namespace, Labels: managedLabels(app),
		OwnerReferences: []metav1.OwnerReference{
			*metav1.NewControllerRef(app, locov1alpha1.GroupVersion.WithKind("Placement")),
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{bucketRootAccessKey: []byte(accessKey), bucketRootSecretKey: []byte(secretKey)},
	}
	err = r.Create(ctx, secret)
	if apierrors.IsAlreadyExists(err) {
		err = r.APIReader.Get(ctx, key, secret)
	}
	return secret, err
}

func randomHex(size int) (string, error) {
	raw := make([]byte, size)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate credentials: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

// ensureBucketServer applies the StatefulSet, Service, ingress policy, route and route timeouts.
func (r *PlacementReconciler) ensureBucketServer(ctx context.Context, app *locov1alpha1.Placement) error {
	objects := []runtime.ApplyConfiguration{
		r.bucketStatefulSet(app),
		bucketService(app),
		r.bucketIngressPolicy(app),
		r.bucketRoute(app),
	}
	opts := managed.ApplyOptions()
	for _, object := range objects {
		if err := r.Apply(ctx, object, opts...); err != nil {
			return fmt.Errorf("apply %T: %w", object, err)
		}
	}
	return r.applyBackendTrafficPolicy(ctx, r.bucketRouteTimeouts(app))
}

func (r *PlacementReconciler) bucketStatefulSet(app *locov1alpha1.Placement) *appsv1ac.StatefulSetApplyConfiguration {
	name := locov1alpha1.PlacementName(app.Spec.ResourceID)
	config := r.Buckets

	vars := []corev1.EnvVar{
		{Name: "RUSTFS_VOLUMES", Value: bucketDataPath},
		{Name: "RUSTFS_ADDRESS", Value: fmt.Sprintf(":%d", bucketPort)},
		{Name: "RUSTFS_REGION", Value: app.Spec.Region},
		{Name: "RUSTFS_CONSOLE_ENABLE", Value: "false"},
		// An empty log directory sends logs to stdout, where the node collector reads them.
		{Name: "RUSTFS_OBS_LOG_DIRECTORY", Value: ""},
		{Name: "RUSTFS_OBS_LOGS_EXPORT_ENABLED", Value: "false"},
		{Name: "RUSTFS_OBS_ENDPOINT", Value: r.Telemetry.otlpHTTPEndpoint()},
		{Name: "RUSTFS_OBS_SERVICE_NAME", Value: app.Spec.Slug},
		{Name: "RUSTFS_OBS_ENVIRONMENT", Value: app.Spec.EnvironmentName},
	}
	env := make([]*corev1ac.EnvVarApplyConfiguration, 0, len(vars))
	for _, v := range vars {
		env = append(env, corev1ac.EnvVar().WithName(v.Name).WithValue(v.Value))
	}
	rootSecret := corev1ac.SecretEnvSource().WithName(bucketRootSecretName(app))
	port := corev1ac.ContainerPort().WithName(applicationPortName).WithContainerPort(bucketPort).
		WithProtocol(corev1.ProtocolTCP)
	probe := func(path string) *corev1ac.ProbeApplyConfiguration {
		action := corev1ac.HTTPGetAction().WithPath(path).WithPort(intstr.FromString(applicationPortName))
		return corev1ac.Probe().WithHTTPGet(action)
	}
	resources := corev1ac.ResourceRequirements().
		WithRequests(config.Resources.Requests).
		WithLimits(config.Resources.Limits)
	security := containerSecurityContext().WithReadOnlyRootFilesystem(true).WithRunAsNonRoot(true)
	container := corev1ac.Container().
		WithName(name).
		WithImage(config.image()).
		WithEnv(env...).
		WithEnvFrom(corev1ac.EnvFromSource().WithSecretRef(rootSecret)).
		WithPorts(port).
		WithReadinessProbe(probe(bucketReadyPath)).
		WithLivenessProbe(probe(bucketLivePath)).
		WithResources(resources).
		WithSecurityContext(security).
		WithVolumeMounts(corev1ac.VolumeMount().WithName(bucketVolume).WithMountPath(bucketDataPath))

	seccomp := corev1ac.SeccompProfile().WithType(corev1.SeccompProfileTypeRuntimeDefault)
	podSecurity := corev1ac.PodSecurityContext().
		WithRunAsUser(bucketUser).
		WithRunAsGroup(bucketUser).
		WithRunAsNonRoot(true).
		WithFSGroup(bucketUser).
		WithFSGroupChangePolicy(corev1.FSGroupChangeOnRootMismatch).
		WithSeccompProfile(seccomp)
	podLabels := workloadLabels(app)
	podLabels[labelAppKubernetesName] = name
	podLabels[managed.LabelComponent] = componentPlacement
	template := corev1ac.PodTemplateSpec().
		WithLabels(podLabels).
		WithSpec(corev1ac.PodSpec().
			WithAutomountServiceAccountToken(false).
			WithSecurityContext(podSecurity).
			WithContainers(container))

	storage := corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(app.Spec.BucketSpec.VolumeSize)}
	claimSpec := corev1ac.PersistentVolumeClaimSpec().
		WithAccessModes(corev1.ReadWriteOnce).
		WithResources(corev1ac.VolumeResourceRequirements().WithRequests(storage))
	if config.StorageClassName != "" {
		claimSpec.WithStorageClassName(config.StorageClassName)
	}
	claim := corev1ac.PersistentVolumeClaim(bucketVolume, "").WithLabels(managedLabels(app)).WithSpec(claimSpec)
	retention := appsv1ac.StatefulSetPersistentVolumeClaimRetentionPolicy().
		WithWhenDeleted(appsv1.DeletePersistentVolumeClaimRetentionPolicyType).
		WithWhenScaled(appsv1.RetainPersistentVolumeClaimRetentionPolicyType)
	selector := metav1ac.LabelSelector().WithMatchLabels(map[string]string{labelApp: name})
	return appsv1ac.StatefulSet(name, app.Namespace).
		WithLabels(workloadLabels(app)).
		WithOwnerReferences(placementOwner(app)).
		WithSpec(appsv1ac.StatefulSetSpec().
			WithReplicas(1).
			WithServiceName(name).
			WithSelector(selector).
			WithTemplate(template).
			WithVolumeClaimTemplates(claim).
			WithPersistentVolumeClaimRetentionPolicy(retention))
}

func bucketService(app *locov1alpha1.Placement) *corev1ac.ServiceApplyConfiguration {
	name := locov1alpha1.PlacementName(app.Spec.ResourceID)
	port := corev1ac.ServicePort().
		WithName(applicationPortName).
		WithProtocol(corev1.ProtocolTCP).
		WithPort(servicePort).
		WithTargetPort(intstr.FromString(applicationPortName))
	return corev1ac.Service(name, app.Namespace).
		WithLabels(managedLabels(app)).
		WithOwnerReferences(placementOwner(app)).
		WithSpec(corev1ac.ServiceSpec().
			WithType(corev1.ServiceTypeClusterIP).
			WithSelector(map[string]string{labelApp: name}).
			WithPorts(port))
}

// bucketIngressPolicy admits the Loco namespace, where the gateway serves the bucket's hostname and the
// controller sets the bucket up; workspace peers reach it through the environment's own policy.
func (r *PlacementReconciler) bucketIngressPolicy(
	app *locov1alpha1.Placement,
) *networkingv1ac.NetworkPolicyApplyConfiguration {
	name := locov1alpha1.PlacementName(app.Spec.ResourceID)
	loco := metav1ac.LabelSelector().WithMatchLabels(map[string]string{labelNamespaceName: r.LocoNamespace})
	peer := networkingv1ac.NetworkPolicyPeer().WithNamespaceSelector(loco)
	rule := networkingv1ac.NetworkPolicyIngressRule().
		WithFrom(peer).
		WithPorts(tcpPort(intstr.FromString(applicationPortName)))
	return networkingv1ac.NetworkPolicy(getGatewayPolicyName(app), app.Namespace).
		WithLabels(managedLabels(app)).
		WithOwnerReferences(placementOwner(app)).
		WithSpec(networkingv1ac.NetworkPolicySpec().
			WithPodSelector(metav1ac.LabelSelector().WithMatchLabels(map[string]string{labelApp: name})).
			WithPolicyTypes(networkingv1.PolicyTypeIngress).
			WithIngress(rule))
}

// bucketRoute sends every path on the bucket's hostname, untouched, to its server over HTTPS only.
func (r *PlacementReconciler) bucketRoute(app *locov1alpha1.Placement) *gatewayac.HTTPRouteApplyConfiguration {
	name := locov1alpha1.PlacementName(app.Spec.ResourceID)
	parentRef := gatewayac.ParentReference().
		WithName(v1Gateway.ObjectName(r.Gateway)).
		WithNamespace(v1Gateway.Namespace(r.LocoNamespace)).
		WithPort(gatewayHTTPSPort)
	backendRef := gatewayac.HTTPBackendRef().
		WithKind("Service").
		WithName(v1Gateway.ObjectName(name)).
		WithPort(servicePort)
	return gatewayac.HTTPRoute(getRouteName(app), app.Namespace).
		WithLabels(managedLabels(app)).
		WithOwnerReferences(placementOwner(app)).
		WithSpec(gatewayac.HTTPRouteSpec().
			WithHostnames(v1Gateway.Hostname(app.Spec.BucketSpec.HostName)).
			WithParentRefs(parentRef).
			WithRules(gatewayac.HTTPRouteRule().WithBackendRefs(backendRef)))
}

func (r *PlacementReconciler) bucketRouteTimeouts(app *locov1alpha1.Placement) *egv1a1.BackendTrafficPolicy {
	routeName := getRouteName(app)
	request := v1Gateway.Duration(r.Buckets.Route.RequestTimeout)
	idle := v1Gateway.Duration(r.Buckets.Route.StreamIdleTimeout)
	return &egv1a1.BackendTrafficPolicy{
		APIVersion: egv1a1.GroupVersion.String(),
		Kind:       egv1a1.KindBackendTrafficPolicy,
		Name:       routeName,
		Namespace:  app.Namespace,
		Labels:     managedLabels(app),
		OwnerReferences: []metav1.OwnerReference{
			*metav1.NewControllerRef(app, locov1alpha1.GroupVersion.WithKind("Placement")),
		},
		Spec: egv1a1.BackendTrafficPolicySpec{
			TargetRefs: []v1Gateway.LocalPolicyTargetReferenceWithSectionName{{
				Group: v1Gateway.GroupName,
				Kind:  kindHTTPRoute,
				Name:  v1Gateway.ObjectName(routeName),
			}},
			Timeout: &egv1a1.Timeout{HTTP: &egv1a1.HTTPTimeout{RequestTimeout: &request, StreamIdleTimeout: &idle}},
		},
	}
}

// observeBucketPod reports the server's pod as the placement's one replica and returns whether it is ready.
func (r *PlacementReconciler) observeBucketPod(
	ctx context.Context,
	app *locov1alpha1.Placement,
	now time.Time,
) (bool, error) {
	if app.Status.Rollout == nil {
		app.Status.Rollout = &locov1alpha1.RolloutStatus{}
	}
	rollout := app.Status.Rollout
	rollout.DesiredReplicas = 1
	rollout.Available, rollout.Healthy = false, false
	rollout.Replicas = nil
	rollout.Problem = nil
	app.Status.ReadyReplicas = 0

	pod := &corev1.Pod{}
	key := client.ObjectKey{Namespace: app.Namespace, Name: locov1alpha1.PlacementName(app.Spec.ResourceID) + "-0"}
	if err := r.Get(ctx, key, pod); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	replica := replicaState(pod, nil, now)
	replica.PlacementRevision = app.Status.ObservedPlacementRevision
	replica.DeploymentID = app.Spec.DeploymentID
	rollout.Replicas = []locov1alpha1.ReplicaStatus{replica}
	if reason := replicaProblemReason(*pod, replica, r.HealthyAfter, now); reason != "" {
		setPlacementProblem(app, reason, replica.Detail)
	}
	if replica.Ready {
		app.Status.ReadyReplicas = 1
	}
	return replica.Ready, nil
}

// markBucketReady records that the server serves the revision the spec names.
func markBucketReady(app *locov1alpha1.Placement, wasHealthy bool, now time.Time) {
	rollout := app.Status.Rollout
	if !wasHealthy || rollout.HealthyAt == nil {
		rollout.HealthyAt = &metav1.Time{Time: now}
	}
	rollout.Available, rollout.Healthy = true, true
	rollout.DeployedRevision = app.Status.ObservedPlacementRevision
}

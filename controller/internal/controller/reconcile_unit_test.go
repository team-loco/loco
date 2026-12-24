package controller

import (
	"context"
	"slices"
	"testing"

	egv1a1 "github.com/envoyproxy/gateway/api/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	v1Gateway "sigs.k8s.io/gateway-api/apis/v1"

	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const testPlatform = "linux/amd64"

const (
	testAppType   = "SERVICE"
	testCPU       = "100m"
	testNamespace = "default"
	testImage     = "registry.example.com/app:v1"
	testHostName  = "app.example.com"
	testRegion    = "us-ca-1"
	testDisk      = "128Mi"
)

func testResources() *locov1alpha1.ResourcesSpec {
	return &locov1alpha1.ResourcesSpec{
		CPU:      testCPU,
		Memory:   "64Mi",
		Replicas: locov1alpha1.ReplicasSpec{Min: 1, Max: 1},
	}
}

var testRestartPolicy = locov1alpha1.RestartPolicySpec{Mode: locov1alpha1.RestartOnFailure, MaxRestarts: 2}

const testDeployTimeout = 600

func testRouting() *locov1alpha1.RoutingSpec {
	return &locov1alpha1.RoutingSpec{HostName: testHostName, PathPrefix: "/", IdleTimeout: 60}
}

func testPlacement() *locov1alpha1.Placement {
	return &locov1alpha1.Placement{
		Name: "resource-1", Namespace: testWorkspaceNamespacePrefix + "env-2", UID: "test-placement-uid",
		Spec: locov1alpha1.PlacementSpec{
			PlacementID:   testPlacementID,
			Disk:          testDisk,
			Region:        testRegion,
			Type:          testAppType,
			ResourceID:    "1",
			Slug:          "app",
			WorkspaceID:   "2",
			EnvironmentID: "env-2",
			ServiceSpec: &locov1alpha1.ServiceSpec{
				Deployment: &locov1alpha1.ServiceDeploymentSpec{
					Platform: testPlatform,
					Image:    testImage,
					Port:     new(int32(8080)),
					Env: map[string]string{
						"ZETA":  "1",
						"ALPHA": "2",
						"MID":   "3",
						"BETA":  "4",
					},
				},
				Resources: &locov1alpha1.ResourcesSpec{
					CPU:      "250m",
					Memory:   "256Mi",
					Replicas: locov1alpha1.ReplicasSpec{Min: 2, Max: 3},
				},
				Routing:              testRouting(),
				RestartPolicy:        testRestartPolicy,
				DeployTimeoutSeconds: testDeployTimeout,
			},
		},
	}
}

func envValue(t *testing.T, dep *appsv1ac.DeploymentApplyConfiguration, name string) (string, bool) {
	t.Helper()
	containers := dep.Spec.Template.Spec.Containers
	if len(containers) != 1 {
		t.Fatalf("expected one container, got %d", len(containers))
	}
	for _, env := range containers[0].Env {
		if ptr.Deref(env.Name, "") == name {
			return ptr.Deref(env.Value, ""), true
		}
	}
	return "", false
}

func TestDesiredDeploymentInlinesPlainEnvAndMountsTheEnvSecret(t *testing.T) {
	app := testPlacement()
	dep := desiredDeployment(
		app,
		testEnvironmentNamespace(app),
		envSecretMount{Mounted: true, Name: locov1alpha1.PlacementEnvSecretName(&app.Spec, 1), Checksum: "abc"},
		testTelemetry(),
		testMinReadySeconds,
		testDrainSeconds,
	)

	for name, want := range app.Spec.ServiceSpec.Deployment.Env {
		if got, ok := envValue(t, dep, name); !ok || got != want {
			t.Errorf("plain env %s = %q, %v; want %q in the pod spec", name, got, ok, want)
		}
	}
	container := dep.Spec.Template.Spec.Containers[0]
	plainStart := len(container.Env) - len(app.Spec.ServiceSpec.Deployment.Env)
	plain := container.Env[plainStart:]
	names := make([]string, 0, len(plain))
	for _, envVar := range plain {
		names = append(names, ptr.Deref(envVar.Name, ""))
	}
	if want := []string{"ALPHA", "BETA", "MID", "ZETA"}; !slices.Equal(names, want) {
		t.Errorf("plain env tail = %v, want %v sorted by name after the system env", names, want)
	}
	if len(container.EnvFrom) != 1 || container.EnvFrom[0].SecretRef == nil {
		t.Fatalf("expected a single secret envFrom, got %+v", container.EnvFrom)
	}
	secretName := ptr.Deref(container.EnvFrom[0].SecretRef.Name, "")
	wantSecretName := locov1alpha1.PlacementEnvSecretName(&app.Spec, 1)
	if secretName != wantSecretName {
		t.Errorf("envFrom secret = %q, want %q", secretName, wantSecretName)
	}
	if got := dep.Spec.Template.Annotations[locolabels.AnnotationEnvSecretChecksum]; got != "abc" {
		t.Errorf("env secret checksum annotation = %q, want abc", got)
	}
	if got := ptr.Deref(dep.Spec.Replicas, 0); got != 2 {
		t.Errorf("replicas = %d, want 2", got)
	}

	dep = desiredDeployment(
		app,
		testEnvironmentNamespace(app),
		envSecretMount{},
		testTelemetry(),
		testMinReadySeconds,
		testDrainSeconds,
	)
	container = dep.Spec.Template.Spec.Containers[0]
	if len(container.EnvFrom) != 0 {
		t.Errorf("envFrom without an env secret = %+v, want none", container.EnvFrom)
	}
	if _, ok := dep.Spec.Template.Annotations[locolabels.AnnotationEnvSecretChecksum]; ok {
		t.Error("env secret checksum annotation set without an env secret")
	}
}

func TestDesiredDeploymentWithoutRouting(t *testing.T) {
	app := testPlacement()
	app.Spec.ServiceSpec.Routing = nil
	dep := desiredDeployment(
		app,
		testEnvironmentNamespace(app),
		envSecretMount{},
		testTelemetry(),
		testMinReadySeconds,
		testDrainSeconds,
	)
	value, ok := envValue(t, dep, "LOCO_PUBLIC_DOMAIN")
	if !ok {
		t.Fatal("LOCO_PUBLIC_DOMAIN missing")
	}
	if value != "" {
		t.Errorf("LOCO_PUBLIC_DOMAIN = %q, want empty", value)
	}
}

func TestDesiredDeploymentUsesSpecResources(t *testing.T) {
	app := testPlacement()
	dep := desiredDeployment(
		app,
		testEnvironmentNamespace(app),
		envSecretMount{},
		testTelemetry(),
		testMinReadySeconds,
		testDrainSeconds,
	)
	container := dep.Spec.Template.Spec.Containers[0]
	requests := *container.Resources.Requests
	limits := *container.Resources.Limits
	quantities := map[corev1.ResourceName]string{
		corev1.ResourceCPU:              "250m",
		corev1.ResourceMemory:           "256Mi",
		corev1.ResourceEphemeralStorage: testDisk,
	}
	for name, want := range quantities {
		request := requests[name]
		limit := limits[name]
		if request.String() != want || limit.String() != want {
			t.Errorf("%s request %s, limit %s, want %s", name, request.String(), limit.String(), want)
		}
	}
	if got := ptr.Deref(container.Ports[0].ContainerPort, 0); got != 8080 {
		t.Errorf("container port = %d, want 8080", got)
	}
}

func TestDeploymentReady(t *testing.T) {
	build := func(generation, observed int64, updated, available int32) *appsv1ac.DeploymentApplyConfiguration {
		status := appsv1ac.DeploymentStatus().
			WithObservedGeneration(observed).
			WithReplicas(2).
			WithUpdatedReplicas(updated).
			WithAvailableReplicas(available)
		return appsv1ac.Deployment("d", "ns").WithGeneration(generation).WithStatus(status)
	}

	noStatus := appsv1ac.Deployment("d", "ns").WithGeneration(1)
	rolledOut := build(3, 3, 2, 2)
	unobserved := build(4, 3, 2, 2)
	inProgress := build(3, 3, 1, 2)
	unavailable := build(3, 3, 2, 1)
	oldReplicaAvailable := build(3, 3, 2, 2)
	oldReplicaAvailable.Status.WithReplicas(3)
	cases := []struct {
		name string
		dep  *appsv1ac.DeploymentApplyConfiguration
		want bool
	}{
		{name: "rolled out", dep: rolledOut, want: true},
		{name: "old replica still available", dep: oldReplicaAvailable, want: false},
		{name: "generation not observed", dep: unobserved, want: false},
		{name: "rollout in progress", dep: inProgress, want: false},
		{name: "not available", dep: unavailable, want: false},
		{name: "no status", dep: noStatus, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := deploymentReady(tc.dep, 2, false); got != tc.want {
				t.Errorf("deploymentReady = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReplicaCountUsesObservedPodReadiness(t *testing.T) {
	app := testPlacement()
	app.Status.Rollout = &locov1alpha1.RolloutStatus{Replicas: []locov1alpha1.ReplicaStatus{
		{Ready: true, State: locov1alpha1.ReplicaFailing},
		{Ready: false, State: locov1alpha1.ReplicaStarting},
	}}
	setReadyReplicas(app)
	if app.Status.ReadyReplicas != 1 {
		t.Fatalf("Pod readiness was hidden by a lagging Deployment status: %+v", app.Status)
	}
}

func TestRemovedRoutingDeletesOnlyThePlacementsOwnRouteAndPolicy(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1Gateway.Install(scheme); err != nil {
		t.Fatalf("install gateway scheme: %v", err)
	}
	if err := egv1a1.AddToScheme(scheme); err != nil {
		t.Fatalf("install Envoy Gateway scheme: %v", err)
	}

	app := testPlacement()
	app.Spec.ServiceSpec.Routing = nil
	other := app.DeepCopy()
	other.Name = "other-placement"
	other.UID = "other-placement-uid"
	namespace := testEnvironmentNamespace(app)
	routeName := getRouteName(app)
	key := client.ObjectKey{Namespace: namespace, Name: routeName}
	owned := func(obj client.Object) client.Object {
		obj.SetName(routeName)
		obj.SetNamespace(namespace)
		obj.SetLabels(managedLabels(other))
		obj.SetOwnerReferences(testOwnerReferences(other))
		return obj
	}
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(owned(&v1Gateway.HTTPRoute{}), owned(&egv1a1.BackendTrafficPolicy{})).Build()
	r := &PlacementReconciler{
		Client:    kubeClient,
		APIReader: kubeClient,
		Gateway:   testGateway,
	}
	testCtx := context.Background()
	objects := []client.Object{&v1Gateway.HTTPRoute{}, &egv1a1.BackendTrafficPolicy{}}

	if err := r.ensureHTTPRoute(testCtx, app); err != nil {
		t.Fatalf("ensureHTTPRoute: %v", err)
	}
	for _, obj := range objects {
		if err := kubeClient.Get(testCtx, key, obj); err != nil {
			t.Fatalf("%T of another placement: %v, want it kept", obj, err)
		}
	}

	if err := r.ensureHTTPRoute(testCtx, other); err != nil {
		t.Fatalf("ensureHTTPRoute: %v", err)
	}
	for _, obj := range objects {
		if err := kubeClient.Get(testCtx, key, obj); !apierrors.IsNotFound(err) {
			t.Fatalf("%T of the owning placement: %v, want it deleted", obj, err)
		}
	}

	if err := r.ensureHTTPRoute(testCtx, other); err != nil {
		t.Fatalf("ensureHTTPRoute without an existing route: %v", err)
	}
}

func TestTraceSamplingSkipsAGatewayWithoutThePolicyAPI(t *testing.T) {
	noMatch := &meta.NoKindMatchError{
		GroupKind: schema.GroupKind{Group: egv1a1.GroupName, Kind: egv1a1.KindBackendTrafficPolicy},
	}
	kubeClient := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		Apply: func(context.Context, client.WithWatch, runtime.ApplyConfiguration, ...client.ApplyOption) error {
			return noMatch
		},
	}).Build()
	r := &PlacementReconciler{Client: kubeClient}
	if err := r.ensureTraceSampling(context.Background(), testPlacement()); err != nil {
		t.Fatalf("ensureTraceSampling without the BackendTrafficPolicy API: %v", err)
	}
}

func TestEnsureHTTPRouteAttachesToTheConfiguredGateway(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1Gateway.Install(scheme); err != nil {
		t.Fatalf("install gateway scheme: %v", err)
	}
	if err := egv1a1.AddToScheme(scheme); err != nil {
		t.Fatalf("install Envoy Gateway scheme: %v", err)
	}
	app := testPlacement()
	app.Spec.ServiceSpec.Routing = testRouting()
	kubeClient := fake.NewClientBuilder().WithScheme(scheme).Build()
	r := &PlacementReconciler{
		Client:        kubeClient,
		APIReader:     kubeClient,
		LocoNamespace: testLocoNamespace,
		Gateway:       testGateway,
	}

	testCtx := context.Background()
	if err := r.ensureHTTPRoute(testCtx, app); err != nil {
		t.Fatalf("ensureHTTPRoute: %v", err)
	}
	route := &v1Gateway.HTTPRoute{}
	key := client.ObjectKey{Namespace: testEnvironmentNamespace(app), Name: getRouteName(app)}
	if err := kubeClient.Get(testCtx, key, route); err != nil {
		t.Fatalf("get route: %v", err)
	}
	parents := route.Spec.ParentRefs
	if len(parents) != 1 || string(parents[0].Name) != testGateway ||
		parents[0].Namespace == nil || string(*parents[0].Namespace) != testLocoNamespace {
		t.Errorf("parent refs = %+v, want %s/%s", parents, testLocoNamespace, testGateway)
	}
}

func TestObservePlacementRevision(t *testing.T) {
	app := testPlacement()
	observePlacementRevision(app)
	if app.Status.ObservedPlacementRevision != 0 {
		t.Fatalf("observed revision without annotations = %d, want 0", app.Status.ObservedPlacementRevision)
	}

	app.Annotations = map[string]string{
		locov1alpha1.KeyPlacementID:       "p1",
		locov1alpha1.KeyPlacementRevision: "7",
	}
	observePlacementRevision(app)
	if app.Status.ObservedPlacementRevision != 7 || app.Status.ObservedDeploymentID != app.Spec.DeploymentID {
		t.Fatalf("observed revision = %d, want 7", app.Status.ObservedPlacementRevision)
	}

	app.Annotations[locov1alpha1.KeyPlacementRevision] = "not-a-number"
	observePlacementRevision(app)
	if app.Status.ObservedPlacementRevision != 7 {
		t.Fatal("an unparseable annotation reset the observed revision")
	}
}

func TestObserveANewPlacementRevisionDropsTheVerdictsOnTheOneBefore(t *testing.T) {
	at := metav1.Now()
	app := testPlacement()
	app.Annotations = map[string]string{locov1alpha1.KeyPlacementRevision: "7"}
	app.Status.ObservedPlacementRevision = 7
	replicas := []locov1alpha1.ReplicaStatus{{UID: "a", PlacementRevision: 7, Ready: true}}
	judged := locov1alpha1.RolloutStatus{
		Available: true, Healthy: true, HealthyAt: &at, ProvenRevision: 6, DeployedRevision: 7, Replicas: replicas,
		Stopped: &locov1alpha1.StoppedRevision{PlacementRevision: 7},
		Problem: &locov1alpha1.Problem{Reason: locov1alpha1.ProblemRestartsExhausted},
	}
	app.Status.Rollout = judged.DeepCopy()

	observePlacementRevision(app)
	if !equality.Semantic.DeepEqual(*app.Status.Rollout, judged) {
		t.Fatalf("rollout of the observed revision = %+v, want it unchanged", app.Status.Rollout)
	}

	app.Annotations[locov1alpha1.KeyPlacementRevision] = "8"
	observePlacementRevision(app)
	want := locov1alpha1.RolloutStatus{ProvenRevision: 6, DeployedRevision: 7, Replicas: replicas}
	if !equality.Semantic.DeepEqual(*app.Status.Rollout, want) {
		t.Fatalf("rollout of a new revision = %+v, want %+v", app.Status.Rollout, want)
	}

	app.Spec.Type = locov1alpha1.ResourceTypeJob
	app.Status.ObservedPlacementRevision = 7
	app.Status.Rollout = judged.DeepCopy()
	observePlacementRevision(app)
	want.Available, want.Healthy, want.HealthyAt = true, true, &at
	if !equality.Semantic.DeepEqual(*app.Status.Rollout, want) {
		t.Fatalf("rollout of a job's new revision = %+v, want %+v", app.Status.Rollout, want)
	}
}

func TestPlacementForObject(t *testing.T) {
	app := testPlacement()
	obj := &corev1.Secret{Namespace: app.Namespace, OwnerReferences: testOwnerReferences(app)}
	testCtx := context.Background()

	requests := placementForObject(testCtx, obj)
	if len(requests) != 1 {
		t.Fatalf("expected one request, got %d", len(requests))
	}
	if requests[0].Namespace != app.Namespace || requests[0].Name != app.Name {
		t.Errorf("request = %v, want %s/%s", requests[0].NamespacedName, app.Namespace, app.Name)
	}

	unowned := &corev1.Secret{}
	if got := placementForObject(testCtx, unowned); len(got) != 0 {
		t.Errorf("expected no requests for an unannotated object, got %v", got)
	}
}

func TestWorkloadSchedulesOnlyOnItsTargetPlatform(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		app := testPlacement()
		app.Spec.ServiceSpec.Deployment.Platform = "linux/" + arch
		template := podTemplate(app, testEnvironmentNamespace(app), envSecretMount{}, TelemetryConfig{},
			&app.Spec.ServiceSpec.Resources.ContainerResources, corev1.RestartPolicyAlways)
		selector := template.Spec.NodeSelector
		if selector[corev1.LabelOSStable] != "linux" || selector[corev1.LabelArchStable] != arch {
			t.Fatalf("target %s selector %v", arch, selector)
		}
	}
}

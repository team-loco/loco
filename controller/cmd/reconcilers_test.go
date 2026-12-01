package main

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/cache"

	"github.com/team-loco/loco/controller/internal/builds"
	"github.com/team-loco/loco/controller/internal/builds/buildstest"
	"github.com/team-loco/loco/controller/internal/controller"
	"github.com/team-loco/loco/controller/internal/managed"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
)

const (
	testLocoNamespace   = "loco-system"
	testGateway         = "eg"
	testWorkspacePrefix = "loco-ws-"
	testPullSecretName  = "registry-pull"
	keyPushSecretName   = "pushSecretName"
	testPushSecretName  = "registry-push"
)

func testApplicationConfig() operatorConfig {
	return operatorConfig{
		LocoNamespace:            testLocoNamespace,
		PullSecretName:           testPullSecretName,
		Gateway:                  testGateway,
		WorkspaceNamespacePrefix: testWorkspacePrefix,
		Telemetry:                testTelemetry(),
		MinReadySeconds:          new(int32(10)),
		DrainSeconds:             new(int32(7)),
		HealthyAfterSeconds:      new(int32(300)),
		DiskRequest:              new(resource.MustParse("256Mi")),
		DiskLimit:                new(resource.MustParse("2Gi")),
	}
}

func testTelemetry() controller.TelemetryConfig {
	return controller.TelemetryConfig{
		Namespace:        "loco-obs",
		CollectorService: "workload-collector",
		GRPCPort:         4317,
		HTTPPort:         4318,
	}
}

func cachedTypes(options cache.Options) []string {
	names := make([]string, 0, len(options.ByObject))
	for obj := range options.ByObject {
		objType := reflect.TypeOf(obj)
		names = append(names, objType.Elem().Name())
	}
	slices.Sort(names)
	return names
}

func TestApplicationReconcilerCachesNoBuildObjects(t *testing.T) {
	setup, err := selectReconciler(reconcilerApplication, testApplicationConfig())
	if err != nil {
		t.Fatalf("selectReconciler: %v", err)
	}
	if got := cachedTypes(setup.cache); slices.Contains(got, "Build") {
		t.Errorf("application cache scopes Build: %v", got)
	}
	buildObject := labels.Set{
		locolabels.LabelManagedBy: locolabels.ControllerManagedBy,
		managed.LabelComponent:    "build",
	}
	for obj, byObject := range setup.cache.ByObject {
		switch obj.(type) {
		case *corev1.Pod, *batchv1.Job:
			if byObject.Label == nil || byObject.Label.Matches(buildObject) {
				t.Errorf("application cache selects build %T objects with %v", obj, byObject.Label)
			}
		}
	}
	if setup.leaderElectionID != applicationLeaderElectionID {
		t.Errorf("leader election id = %q", setup.leaderElectionID)
	}
}

func TestBuildReconcilerCachesOnlyBuildObjectsInTheBuildNamespace(t *testing.T) {
	overrides := map[string]any{"namespace": "builds-test", keyPushSecretName: testPushSecretName}
	rawBuildConfig, err := buildstest.ChartConfigJSON(overrides)
	if err != nil {
		t.Fatalf("read the chart's build values: %v", err)
	}
	setup, err := selectReconciler(
		reconcilerBuild,
		operatorConfig{LocoNamespace: testLocoNamespace, RawBuildConfig: rawBuildConfig},
	)
	if err != nil {
		t.Fatalf("selectReconciler: %v", err)
	}
	got := cachedTypes(setup.cache)
	want := []string{"Build", "Job", "Pod"}
	if !slices.Equal(got, want) {
		t.Fatalf("build cache scopes %v, want %v", got, want)
	}
	for obj, byObject := range setup.cache.ByObject {
		if _, ok := byObject.Namespaces["builds-test"]; !ok || len(byObject.Namespaces) != 1 {
			t.Errorf("%T is cached in %v, want only builds-test", obj, byObject.Namespaces)
		}
	}
	if setup.leaderElectionID == applicationLeaderElectionID {
		t.Errorf("build reconciler shares the application leader election id")
	}
}

func TestSelectReconcilerRejectsUnknownNames(t *testing.T) {
	for _, name := range []string{"", "all", "application,build"} {
		if _, err := selectReconciler(name, operatorConfig{}); err == nil {
			t.Errorf("selectReconciler(%q) succeeded", name)
		}
	}
}

func TestBuildReconcilerRequiresTheChartBuildConfig(t *testing.T) {
	_, cause := builds.ParseConfig("")
	for errors.Unwrap(cause) != nil {
		cause = errors.Unwrap(cause)
	}
	if _, err := selectReconciler(reconcilerBuild, operatorConfig{}); err == nil || !errors.Is(err, cause) {
		t.Fatalf("selectReconciler: err = %v, want %v", err, cause)
	}
}

func TestApplicationReconcilerRequiresItsSettings(t *testing.T) {
	withoutGateway := testApplicationConfig()
	withoutGateway.Gateway = ""
	if _, err := selectReconciler(reconcilerApplication, withoutGateway); !errors.Is(err, errGatewayMissing) {
		t.Errorf("without a gateway: err = %v, want %v", err, errGatewayMissing)
	}
	withoutPrefix := testApplicationConfig()
	withoutPrefix.WorkspaceNamespacePrefix = ""
	if _, err := selectReconciler(reconcilerApplication, withoutPrefix); !errors.Is(err, errWorkspacePrefixMissing) {
		t.Errorf("without a workspace prefix: err = %v, want %v", err, errWorkspacePrefixMissing)
	}
	withoutDrain := testApplicationConfig()
	withoutDrain.DrainSeconds = nil
	if _, err := selectReconciler(reconcilerApplication, withoutDrain); !errors.Is(err, errDrainSecondsMissing) {
		t.Errorf("without drain seconds: err = %v, want %v", err, errDrainSecondsMissing)
	}
	withoutHealthyAfter := testApplicationConfig()
	withoutHealthyAfter.HealthyAfterSeconds = nil
	if _, err := selectReconciler(reconcilerApplication, withoutHealthyAfter); !errors.Is(err, errHealthyAfterMissing) {
		t.Errorf("without healthy after seconds: err = %v, want %v", err, errHealthyAfterMissing)
	}
	withoutMinReady := testApplicationConfig()
	withoutMinReady.MinReadySeconds = nil
	if _, err := selectReconciler(reconcilerApplication, withoutMinReady); !errors.Is(err, errMinReadySecondsMissing) {
		t.Errorf("without min ready seconds: err = %v, want %v", err, errMinReadySecondsMissing)
	}
	withoutDisk := testApplicationConfig()
	withoutDisk.DiskLimit = nil
	if _, err := selectReconciler(reconcilerApplication, withoutDisk); !errors.Is(err, errDiskLimitMissing) {
		t.Errorf("without a disk limit: err = %v, want %v", err, errDiskLimitMissing)
	}
	requestAboveLimit := testApplicationConfig()
	requestAboveLimit.DiskRequest = new(resource.MustParse("3Gi"))
	if _, err := selectReconciler(reconcilerApplication, requestAboveLimit); !errors.Is(err, errDiskRequestAboveLimit) {
		t.Errorf("disk request above limit: err = %v, want %v", err, errDiskRequestAboveLimit)
	}
}

func TestRegistryTokenModeRejectsTheStaticRegistrySecrets(t *testing.T) {
	application := testApplicationConfig()
	application.RegistryTokenMode = true
	if _, err := selectReconciler(reconcilerApplication, application); !errors.Is(err, errStaticSecretInTokenMode) {
		t.Errorf("application with a pull secret: err = %v, want %v", err, errStaticSecretInTokenMode)
	}

	withPush, err := buildstest.ChartConfigJSON(map[string]any{keyPushSecretName: testPushSecretName})
	if err != nil {
		t.Fatalf("read the chart's build values: %v", err)
	}
	withoutPush, err := buildstest.ChartConfigJSON(nil)
	if err != nil {
		t.Fatalf("read the chart's build values: %v", err)
	}
	cases := map[string]operatorConfig{
		"push secret": {LocoNamespace: testLocoNamespace, RawBuildConfig: withPush},
		"pull secret": {
			LocoNamespace:  testLocoNamespace,
			RawBuildConfig: withoutPush,
			PullSecretName: testPullSecretName,
		},
	}
	for name, operator := range cases {
		t.Run(name, func(t *testing.T) {
			operator.RegistryTokenMode = true
			if _, err := selectReconciler(reconcilerBuild, operator); !errors.Is(err, errStaticSecretInTokenMode) {
				t.Errorf("build with a %s: err = %v, want %v", name, err, errStaticSecretInTokenMode)
			}
		})
	}
}

func TestRegistryTokenModeStartsWithoutStaticRegistrySecrets(t *testing.T) {
	application := testApplicationConfig()
	application.PullSecretName = ""
	application.RegistryTokenMode = true
	if _, err := selectReconciler(reconcilerApplication, application); err != nil {
		t.Errorf("application: %v", err)
	}
	rawBuildConfig, err := buildstest.ChartConfigJSON(nil)
	if err != nil {
		t.Fatalf("read the chart's build values: %v", err)
	}
	build := operatorConfig{LocoNamespace: testLocoNamespace, RawBuildConfig: rawBuildConfig, RegistryTokenMode: true}
	if _, err := selectReconciler(reconcilerBuild, build); err != nil {
		t.Errorf("build: %v", err)
	}
}

func TestRegistrySecretsRequireTheLocoNamespace(t *testing.T) {
	withoutNamespace := testApplicationConfig()
	withoutNamespace.LocoNamespace = ""
	if _, err := selectReconciler(reconcilerApplication, withoutNamespace); !errors.Is(err, errNoLocoNamespace) {
		t.Errorf("application with a pull secret: err = %v, want %v", err, errNoLocoNamespace)
	}
	tokenMode := withoutNamespace
	tokenMode.PullSecretName = ""
	tokenMode.RegistryTokenMode = true
	if _, err := selectReconciler(reconcilerApplication, tokenMode); !errors.Is(err, errNoLocoNamespace) {
		t.Errorf("application in token mode: err = %v, want %v", err, errNoLocoNamespace)
	}

	rawBuildConfig, err := buildstest.ChartConfigJSON(map[string]any{keyPushSecretName: testPushSecretName})
	if err != nil {
		t.Fatalf("read the chart's build values: %v", err)
	}
	build := operatorConfig{RawBuildConfig: rawBuildConfig}
	if _, err := selectReconciler(reconcilerBuild, build); !errors.Is(err, errNoLocoNamespace) {
		t.Errorf("build with a push secret: err = %v, want %v", err, errNoLocoNamespace)
	}
}

func TestBuildReconcilerRequiresAPushSecretOutsideTokenMode(t *testing.T) {
	rawBuildConfig, err := buildstest.ChartConfigJSON(nil)
	if err != nil {
		t.Fatalf("read the chart's build values: %v", err)
	}
	build := operatorConfig{LocoNamespace: testLocoNamespace, RawBuildConfig: rawBuildConfig}
	if _, err := selectReconciler(reconcilerBuild, build); !errors.Is(err, errNoPushSecret) {
		t.Errorf("err = %v, want %v", err, errNoPushSecret)
	}
}

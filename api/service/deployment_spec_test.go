package service

import (
	"encoding/json"
	"errors"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const testPlatform = "linux/amd64"

const testImage = "registry.loco.test/app@sha256:" +
	"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

const (
	testRegion              = "us-ca-1"
	testDefaultCPU          = "150m"
	testDefaultMemory       = "192Mi"
	testIdleTimeout         = 45
	testServicePort         = 8000
	testHealthPath          = "/health"
	testHealthInterval      = 30
	testHealthTimeout       = 5
	testHealthFailThreshold = 3
	testRegionCPU           = "100m"
	testRegionMemory        = "64Mi"
	testHostname            = "svc.loco.test"
)

func testServiceDefaults() servicedefaults.Defaults {
	return servicedefaults.Defaults{
		TargetPlatform:           testPlatform,
		CPU:                      testDefaultCPU,
		Disk:                     "128Mi",
		CPUTarget:                65,
		Memory:                   testDefaultMemory,
		MinReplicas:              2,
		MaxReplicas:              3,
		PathPrefix:               "/",
		IdleTimeout:              testIdleTimeout,
		HealthPath:               testHealthPath,
		HealthInterval:           testHealthInterval,
		HealthTimeout:            testHealthTimeout,
		HealthFailThreshold:      testHealthFailThreshold,
		HealthStartupGracePeriod: 0,
		MaxRestarts:              5,
		DeployTimeout:            600,
		CronTimeout:              3600,
		CronMinInterval:          300,
	}
}

func testResourceSpec() *resourcev1.ResourceSpec {
	region := &resourcev1.RegionTarget{
		Enabled:     true,
		Cpu:         testRegionCPU,
		Memory:      testRegionMemory,
		MinReplicas: 1,
		MaxReplicas: 1,
	}
	service := &resourcev1.ServiceSpec{Regions: map[string]*resourcev1.RegionTarget{testRegion: region}}
	return &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Service{Service: service}}
}

func testDeploymentSpec(port int32) *deploymentv1.DeploymentSpec {
	build := &deploymentv1.BuildSource{Type: buildSourceTypeImage, Image: testImage}
	service := &deploymentv1.ServiceDeploymentSpec{Build: build, Port: &port}
	return &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: service}}
}

func testServiceResource() genDb.Resource {
	return genDb.Resource{
		ID:          uuid.New(),
		WorkspaceID: uuid.New(),
		Slug:        planSvc,
		Type:        genDb.ResourceTypeService,
	}
}

func mergedTestSpec(
	t *testing.T,
	resourceSpec *resourcev1.ResourceSpec,
	requestSpec *deploymentv1.DeploymentSpec,
) *deploymentv1.DeploymentSpec {
	t.Helper()
	merged, err := converter.MergeDeploymentSpec(resourceSpec, requestSpec, []string{testRegion}, testServiceDefaults())
	if err != nil {
		t.Fatalf("MergeDeploymentSpec: %v", err)
	}
	if err := freezeDeploymentDefaults(
		merged.GetService(),
		genDb.ResourceEnvironment{},
		testServiceDefaults(),
	); err != nil {
		t.Fatalf("freeze deployment defaults: %v", err)
	}
	return merged
}

func testDesiredSpecFrom(
	t *testing.T,
	resourceSpec *resourcev1.ResourceSpec,
	requestSpec *deploymentv1.DeploymentSpec,
) desiredSpecFunc {
	t.Helper()
	return testDesiredSpecAt(t, testHostname, resourceSpec, requestSpec)
}

func testDesiredSpecAt(
	t *testing.T,
	hostname string,
	resourceSpec *resourcev1.ResourceSpec,
	requestSpec *deploymentv1.DeploymentSpec,
) desiredSpecFunc {
	t.Helper()
	merged := mergedTestSpec(t, resourceSpec, requestSpec)
	return testRenderer(hostname).specFor(merged, testRegion)
}

// desiredSpecFunc renders one region's placement payload for a deployment ID.
type desiredSpecFunc func(deploymentID uuid.UUID) ([]byte, error)

func testRenderer(hostname string) placementRenderer {
	return placementRenderer{
		resource:        testServiceResource(),
		organizationID:  uuid.New(),
		hostname:        hostname,
		environmentID:   uuid.New(),
		environmentName: "prod",
		defaults:        testServiceDefaults(),
	}
}

func (r placementRenderer) specFor(spec *deploymentv1.DeploymentSpec, region string) desiredSpecFunc {
	return func(deploymentID uuid.UUID) ([]byte, error) { return r.payload(spec, deploymentID, region) }
}

func testDesiredSpec(t *testing.T, port int32) desiredSpecFunc {
	t.Helper()
	resourceSpec := testResourceSpec()
	requestSpec := testDeploymentSpec(port)
	return testDesiredSpecFrom(t, resourceSpec, requestSpec)
}

func TestDesiredSpecAcceptsValidSpec(t *testing.T) {
	t.Parallel()
	buildSpec := testDesiredSpec(t, 8080)
	if _, err := buildSpec(uuid.New()); err != nil {
		t.Fatalf("valid spec rejected: %v", err)
	}
}

func TestDesiredSpecAcceptsPortBelow1024(t *testing.T) {
	t.Parallel()
	buildSpec := testDesiredSpec(t, 80)
	if _, err := buildSpec(uuid.New()); err != nil {
		t.Fatalf("port 80 rejected: %v", err)
	}
}

func TestDesiredSpecRejectsInvalidSpecAsInvalidArgument(t *testing.T) {
	t.Parallel()
	buildSpec := testDesiredSpec(t, 65536)
	_, specErr := buildSpec(uuid.New())
	if specErr == nil {
		t.Fatal("port 65536 passed validation")
	}

	joined := errors.Join(errDesiredSpec, specErr)
	wantCode(t, joined, connect.CodeInvalidArgument)
	want := "invalid deployment spec: invalid deployment: port must be between 1 and 65535, got 65536"
	if msg := publicError(joined).Message(); msg != want {
		t.Fatalf("message = %q, want %q", msg, want)
	}
}

func TestDesiredSpecRejectsUnknownRegionAsInvalidArgument(t *testing.T) {
	t.Parallel()
	resourceSpec := testResourceSpec()
	deploymentSpec := mergedTestSpec(t, resourceSpec, testDeploymentSpec(8080))
	buildSpec := testRenderer(testHostname).specFor(deploymentSpec, "us-va-1")
	_, specErr := buildSpec(uuid.New())
	joined := errors.Join(errDesiredSpec, specErr)
	wantCode(t, joined, connect.CodeInvalidArgument)
}

func TestDesiredSpecKeepsOtherSpecFailuresInternal(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	wantServerFailure(t, errors.Join(errDesiredSpec, boom))
}

func applicationPayload(t *testing.T, buildSpec desiredSpecFunc) locoControllerV1.PlacementPayload {
	t.Helper()
	raw, err := buildSpec(uuid.New())
	if err != nil {
		t.Fatalf("build spec: %v", err)
	}
	var payload locoControllerV1.PlacementPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	return payload
}

func TestDesiredSpecFillsOmittedValuesFromConfiguredDefaults(t *testing.T) {
	t.Parallel()
	resourceSpec := testResourceSpec()
	region := resourceSpec.GetService().GetRegions()[testRegion]
	region.Cpu = ""
	region.Memory = ""
	region.MinReplicas = 0
	region.MaxReplicas = 0
	resourceSpec.GetService().Routing = &resourcev1.RoutingConfig{Port: new(int32(8080))}

	payload := applicationPayload(t, testDesiredSpecFrom(t, resourceSpec, testDeploymentSpec(8080)))
	service := payload.AppSpec.ServiceSpec
	resources := service.Resources
	if resources.CPU != testDefaultCPU || resources.Memory != testDefaultMemory {
		t.Errorf("cpu %q, memory %q, want the configured %q and %q",
			resources.CPU, resources.Memory, testDefaultCPU, testDefaultMemory)
	}
	if resources.Replicas.Min != 2 || resources.Replicas.Max != 3 {
		t.Errorf("replicas = %+v, want the configured 2 and 3", resources.Replicas)
	}
	if service.Routing.PathPrefix != "/" || service.Routing.IdleTimeout != testIdleTimeout {
		t.Errorf("routing = %+v, want the configured path prefix and idle timeout", service.Routing)
	}
}

func TestDesiredSpecPrefersExplicitValues(t *testing.T) {
	t.Parallel()
	resourceSpec := testResourceSpec()
	resourceSpec.GetService().Routing = &resourcev1.RoutingConfig{PathPrefix: "/api", IdleTimeout: 120}
	requestSpec := testDeploymentSpec(8080)
	request := requestSpec.GetService()
	cpu := "250m"
	maxReplicas := int32(2)
	request.Regions = map[string]*deploymentv1.RegionDeploymentTarget{
		testRegion: {Cpu: &cpu, MaxReplicas: &maxReplicas},
	}

	payload := applicationPayload(t, testDesiredSpecFrom(t, resourceSpec, requestSpec))
	service := payload.AppSpec.ServiceSpec
	resources := service.Resources
	if resources.CPU != cpu {
		t.Errorf("cpu = %q, want the request's %q", resources.CPU, cpu)
	}
	if resources.Memory != testRegionMemory || resources.Replicas.Min != 1 {
		t.Errorf("memory %q, min replicas %d, want the region's 64Mi and 1", resources.Memory, resources.Replicas.Min)
	}
	if resources.Replicas.Max != maxReplicas {
		t.Errorf("max replicas = %d, want the request's %d", resources.Replicas.Max, maxReplicas)
	}
	if service.Routing.PathPrefix != "/api" || service.Routing.IdleTimeout != 120 {
		t.Errorf("routing = %+v, want the resource's /api and 120", service.Routing)
	}
}

func TestDesiredSpecRoutesTheHostnameWithDefaultsWhenRoutingIsUnset(t *testing.T) {
	t.Parallel()
	buildSpec := testDesiredSpec(t, 8080)
	payload := applicationPayload(t, buildSpec)
	want := &locoControllerV1.RoutingSpec{HostName: testHostname, PathPrefix: "/", IdleTimeout: testIdleTimeout}
	if got := payload.AppSpec.ServiceSpec.Routing; got == nil || *got != *want {
		t.Fatalf("routing = %+v, want %+v", got, want)
	}
}

func TestDesiredSpecWithoutAHostnameHasNoRouting(t *testing.T) {
	t.Parallel()
	resourceSpec := testResourceSpec()
	resourceSpec.GetService().Routing = &resourcev1.RoutingConfig{Port: new(int32(8080))}

	requestSpec := testDeploymentSpec(8080)
	buildSpec := testDesiredSpecAt(t, "", resourceSpec, requestSpec)
	payload := applicationPayload(t, buildSpec)
	if routing := payload.AppSpec.ServiceSpec.Routing; routing != nil {
		t.Fatalf("routing = %+v, want none without a hostname", routing)
	}
}

func TestValidateQuantitiesRejectsInvalidValues(t *testing.T) {
	t.Parallel()
	valid := mergedTestSpec(t, testResourceSpec(), testDeploymentSpec(8080)).GetService()
	if err := validateQuantities(valid); err != nil {
		t.Fatalf("valid quantities rejected: %v", err)
	}

	badCPU := "lots"
	invalidCPU := mergedTestSpec(t, testResourceSpec(), testDeploymentSpec(8080)).GetService()
	invalidCPU.GetRegions()[testRegion].Cpu = &badCPU
	if err := validateQuantities(invalidCPU); !errors.Is(err, servicedefaults.ErrInvalidCPU) {
		t.Errorf("cpu %q = %v, want ErrInvalidCPU", badCPU, err)
	}

	badMemory := "a lot"
	invalidMemory := mergedTestSpec(t, testResourceSpec(), testDeploymentSpec(8080)).GetService()
	invalidMemory.GetRegions()[testRegion].Memory = &badMemory
	if err := validateQuantities(invalidMemory); !errors.Is(err, servicedefaults.ErrInvalidMemory) {
		t.Errorf("memory %q = %v, want ErrInvalidMemory", badMemory, err)
	}
}

func TestDesiredSpecCarriesTheSlug(t *testing.T) {
	t.Parallel()
	payload := applicationPayload(t, testDesiredSpec(t, 7070))
	encoded, err := json.Marshal(payload.AppSpec)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["slug"] != planSvc {
		t.Fatalf("Application slug = %v, want svc", fields["slug"])
	}
}

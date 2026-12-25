package configplan

import (
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"

	"github.com/team-loco/loco/api/pkg/appdomain"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	"github.com/team-loco/loco/api/pkg/varref"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/observabilityconfig"
)

const (
	testPartial    = webService
	testRegion     = "us-ca-1"
	testImage      = "ghcr.io/acme/worker:1.4.2"
	webService     = "web"
	workerService  = "worker"
	apiService     = "api"
	oldService     = "old"
	otherPartial   = "backend"
	sessionSecret  = "SESSION_KEY"
	logLevelKey    = "LOG_LEVEL"
	logLevelPath   = "env." + logLevelKey
	testRegionPath = "regions." + testRegion
	logLevelInfo   = "info"
	testCPU        = "250m"
	testMemory     = "512Mi"
	appDomain      = "app.example.com"
	testAppDomain  = "example.com"
	testPinned     = "ghcr.io/acme/worker@sha256:7781a08afca1adb11b6294ca81ee6e04f9fc677f4f04c9d9daf2b0e068f5e89a"
)

func testDefaults() servicedefaults.Defaults {
	return servicedefaults.Defaults{
		CPU:                 "100m",
		Memory:              "256Mi",
		Disk:                "128Mi",
		MinReplicas:         1,
		MaxReplicas:         2,
		PathPrefix:          "/",
		IdleTimeout:         60,
		HealthPath:          "/health",
		HealthInterval:      30,
		HealthTimeout:       5,
		HealthFailThreshold: 3,
	}
}

func fileService() locofile.Service {
	port := int32(3000)
	minReplicas, maxReplicas := int32(1), int32(3)
	return locofile.Service{
		Dockerfile: locofile.DefaultDockerfile,
		Port:       &port,
		Routing:    &locofile.Routing{},
		Domains:    []string{appDomain},
		Env:        map[string]string{logLevelKey: logLevelInfo},
		Regions: map[string]locofile.Region{
			testRegion: {
				CPU:      testCPU,
				Memory:   testMemory,
				Replicas: &locofile.Replicas{Min: &minReplicas, Max: &maxReplicas},
			},
		},
	}
}

func liveState() State {
	return State{
		Observability: observabilityconfig.Defaults(),
		Dockerfile:    locofile.DefaultDockerfile,
		Context:       locofile.DefaultContext,
		Port:          new(int32(3000)),
		Routing:       &Routing{PathPrefix: "/", IdleTimeout: 60},
		Domains:       []string{appDomain},
		Env:           map[string]string{logLevelKey: logLevelInfo},
		Regions: map[string]Region{
			testRegion: {CPU: testCPU, Memory: testMemory, MinReplicas: 1, MaxReplicas: 3},
		},
	}
}

const (
	apiKeySecret       = "API_KEY"
	testMaxSecretBytes = 1024
)

// input plans services against live, whose entries without a type are services.
func input(services map[string]locofile.Service, live ...Service) Input {
	for i := range live {
		if live[i].Type == resourcev1.ResourceType_RESOURCE_TYPE_UNSPECIFIED {
			live[i].Type = resourcev1.ResourceType_RESOURCE_TYPE_SERVICE
		}
	}
	return Input{
		Partial:        testPartial,
		Services:       services,
		Environments:   []string{"prod"},
		Clusters:       []appdomain.Cluster{testCluster(testRegion)},
		MaxSecretBytes: testMaxSecretBytes,
		Live:           live,
		Defaults:       testDefaults(),
		Images:         map[string]ImageResult{testImage: {Pinned: testPinned}},
	}
}

func testCluster(region string) appdomain.Cluster {
	return appdomain.Cluster{
		Name: "cluster-" + region, Region: region, Domains: []string{testAppDomain}, ObjectStore: true,
	}
}

func compute(t *testing.T, in Input) Plan {
	t.Helper()
	plan, err := Compute(in)
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	return plan
}

func onlyOperation(t *testing.T, plan Plan) Operation {
	t.Helper()
	if len(plan.Errors) > 0 {
		t.Fatalf("errors = %v, want none", plan.Errors)
	}
	if len(plan.Operations) != 1 {
		t.Fatalf("operations = %v, want one", plan.Operations)
	}
	return plan.Operations[0]
}

func onlyError(t *testing.T, plan Plan, want error) Error {
	t.Helper()
	if len(plan.Operations) != 0 {
		t.Fatalf("operations = %v, want none alongside errors", plan.Operations)
	}
	if len(plan.Errors) != 1 {
		t.Fatalf("errors = %v, want one", plan.Errors)
	}
	if !errors.Is(plan.Errors[0].Err, want) {
		t.Fatalf("error = %v, want %v", plan.Errors[0].Err, want)
	}
	return plan.Errors[0]
}

func TestOmittedFieldsAreFilledWithDefaultsAndNotChanges(t *testing.T) {
	live := Service{
		Name:           webService,
		Partial:        testPartial,
		Built:          true,
		RunningRegions: []string{testRegion},
		State:          liveState(),
	}
	plan := compute(t, input(map[string]locofile.Service{webService: fileService()}, live))
	if len(plan.Operations) != 0 || len(plan.Errors) != 0 {
		t.Fatalf("plan = %+v, want no operations for a service that matches the file", plan)
	}
	if desired, listed := plan.Desired[webService]; !listed || !reflect.DeepEqual(desired, liveState()) {
		t.Fatalf("desired = %+v listed %v, want the unchanged service's state", desired, listed)
	}
}

func TestNewServiceIsACreateListingEveryField(t *testing.T) {
	plan := compute(t, input(map[string]locofile.Service{webService: fileService()}))
	op := onlyOperation(t, plan)
	if op.Kind != KindCreate || !op.NeedsDeploy || op.Destructive {
		t.Fatalf("operation = %+v, want a create that needs a deploy", op)
	}
	want := []Change{
		{Path: "context", After: locofile.DefaultContext},
		{Path: "dockerfile", After: locofile.DefaultDockerfile},
		{Path: "domains", After: "[app.example.com]"},
		{Path: logLevelPath, After: logLevelInfo},
		{Path: "observability.injectOtel", After: strconv.FormatBool(true)},
		{Path: "observability.traceSampling", After: "100"},
		{Path: "port", After: "3000"},
		{Path: "regions.us-ca-1.cpu", After: testCPU},
		{Path: "regions.us-ca-1.memory", After: testMemory},
		{Path: "regions.us-ca-1.replicas.max", After: "3"},
		{Path: "regions.us-ca-1.replicas.min", After: "1"},
		{Path: "routing.idleTimeout", After: "60"},
		{Path: "routing.pathPrefix", After: "/"},
	}
	if !reflect.DeepEqual(want, op.Changes) {
		t.Fatalf("changes = %v, want %v", op.Changes, want)
	}
	if !reflect.DeepEqual(op.Desired, liveState()) {
		t.Fatalf("desired = %+v, want the file service with defaults filled", op.Desired)
	}
}

func TestChangedFieldsMakeAnUpdate(t *testing.T) {
	service := fileService()
	service.Env["LOG_LEVEL"] = "debug"
	live := Service{
		Name:           webService,
		Partial:        testPartial,
		Built:          true,
		RunningRegions: []string{testRegion},
		State:          liveState(),
	}
	in := input(map[string]locofile.Service{webService: service}, live)

	op := onlyOperation(t, compute(t, in))
	if op.Kind != KindUpdate || op.NeedsDeploy || op.Destructive {
		t.Fatalf("operation = %+v, want an update", op)
	}
	want := []Change{
		{Path: logLevelPath, Before: logLevelInfo, After: "debug"},
	}
	if !reflect.DeepEqual(want, op.Changes) {
		t.Fatalf("changes = %v, want %v", op.Changes, want)
	}
}

func TestRemovedRoutingAndEnvShowAsChanges(t *testing.T) {
	service := fileService()
	service.Routing = nil
	service.Env = nil
	live := Service{
		Name:           webService,
		Partial:        testPartial,
		Built:          true,
		RunningRegions: []string{testRegion},
		State:          liveState(),
	}
	live.State.Routing = &Routing{PathPrefix: "/custom", IdleTimeout: 120}
	op := onlyOperation(t, compute(t, input(map[string]locofile.Service{webService: service}, live)))
	want := []Change{
		{Path: logLevelPath, Before: logLevelInfo},
		{Path: "routing.idleTimeout", Before: "120", After: "60"},
		{Path: "routing.pathPrefix", Before: "/custom", After: "/"},
	}
	if !reflect.DeepEqual(want, op.Changes) {
		t.Fatalf("changes = %v, want %v", op.Changes, want)
	}
}

func TestUnownedServiceIsImported(t *testing.T) {
	live := Service{Name: webService, Built: true, RunningRegions: []string{testRegion}, State: liveState()}
	op := onlyOperation(t, compute(t, input(map[string]locofile.Service{webService: fileService()}, live)))
	if op.Kind != KindImport || len(op.Changes) != 0 || op.Destructive {
		t.Fatalf("operation = %+v, want an import without changes", op)
	}
}

func TestRemovingARunningRegionIsDestructive(t *testing.T) {
	const movedRegion = "us-va-1"
	service := fileService()
	service.Regions = map[string]locofile.Region{movedRegion: service.Regions[testRegion]}
	for _, partial := range []string{testPartial, ""} {
		live := Service{
			Name:           webService,
			Partial:        partial,
			Built:          true,
			RunningRegions: []string{testRegion},
			State:          liveState(),
		}
		in := input(map[string]locofile.Service{webService: service}, live)
		in.Clusters = []appdomain.Cluster{testCluster(testRegion), testCluster(movedRegion)}
		op := onlyOperation(t, compute(t, in))
		if !op.Destructive {
			t.Fatalf("%v operation = %+v, want destructive for the stopped region", op.Kind, op)
		}
	}
}

func TestRemovingARegionThatDoesNotRunIsNotDestructive(t *testing.T) {
	const movedRegion = "us-va-1"
	service := fileService()
	service.Regions = map[string]locofile.Region{movedRegion: service.Regions[testRegion]}
	live := Service{Name: webService, Partial: testPartial, Built: true, State: liveState()}
	in := input(map[string]locofile.Service{webService: service}, live)
	in.Clusters = []appdomain.Cluster{testCluster(testRegion), testCluster(movedRegion)}
	if op := onlyOperation(t, compute(t, in)); op.Destructive {
		t.Fatalf("operation = %+v, want no confirmation for a region nothing runs in", op)
	}
}

func TestOwnedServiceAbsentFromTheFileIsADestructiveDelete(t *testing.T) {
	live := Service{
		Name:           oldService,
		Partial:        testPartial,
		Built:          true,
		RunningRegions: []string{testRegion},
		State:          liveState(),
	}
	op := onlyOperation(t, compute(t, input(map[string]locofile.Service{}, live)))
	if op.Kind != KindDelete || !op.Destructive || op.Service != oldService {
		t.Fatalf("operation = %+v, want a destructive delete of old", op)
	}
}

func TestAnotherPartialsServiceIsIgnoredWhenAbsentFromTheFile(t *testing.T) {
	live := Service{
		Name:           apiService,
		Partial:        otherPartial,
		Built:          true,
		RunningRegions: []string{testRegion},
		State:          liveState(),
	}
	plan := compute(t, input(map[string]locofile.Service{}, live))
	if len(plan.Operations) != 0 || len(plan.Errors) != 0 {
		t.Fatalf("plan = %+v, want nothing", plan)
	}
}

func TestAnotherPartialsServiceNamedInTheFileIsAnError(t *testing.T) {
	live := Service{
		Name:           webService,
		Partial:        otherPartial,
		Built:          true,
		RunningRegions: []string{testRegion},
		State:          liveState(),
	}
	plan := compute(t, input(map[string]locofile.Service{webService: fileService()}, live))
	planErr := onlyError(t, plan, ErrOwnedByOtherPartial)
	if planErr.Service != webService {
		t.Fatalf("error service = %q, want web", planErr.Service)
	}
}

func TestSourceServiceWithoutABuildNeedsADeploy(t *testing.T) {
	live := Service{Name: webService, Partial: testPartial, RunningRegions: []string{testRegion}, State: liveState()}
	op := onlyOperation(t, compute(t, input(map[string]locofile.Service{webService: fileService()}, live)))
	if op.Kind != KindUpdate || len(op.Changes) != 0 || !op.NeedsDeploy {
		t.Fatalf("operation = %+v, want an update with no changes that needs a deploy", op)
	}
}

func TestChangedBuildInputsNeedADeploy(t *testing.T) {
	service := fileService()
	service.Dockerfile = "build/Dockerfile"
	service.Context = "services/web"
	live := Service{
		Name:           webService,
		Partial:        testPartial,
		Built:          true,
		RunningRegions: []string{testRegion},
		State:          liveState(),
	}
	op := onlyOperation(t, compute(t, input(map[string]locofile.Service{webService: service}, live)))
	if op.Kind != KindUpdate || !op.NeedsDeploy {
		t.Fatalf("operation = %+v, want an update that needs a deploy", op)
	}
	want := []Change{
		{Path: "context", Before: locofile.DefaultContext, After: "services/web"},
		{Path: "dockerfile", Before: locofile.DefaultDockerfile, After: "build/Dockerfile"},
	}
	if !reflect.DeepEqual(want, op.Changes) {
		t.Fatalf("changes = %v, want %v", op.Changes, want)
	}
}

func TestSwitchingBetweenRailpackAndADockerfileNeedsADeploy(t *testing.T) {
	railpack := fileService()
	railpack.Dockerfile = ""
	railpackLive := liveState()
	railpackLive.Dockerfile = ""
	cases := map[string]struct {
		file   locofile.Service
		live   State
		change Change
	}{
		"to Railpack": {
			file: railpack, live: liveState(), change: Change{Path: pathDockerfile, Before: locofile.DefaultDockerfile},
		},
		"to a Dockerfile": {
			file:   fileService(),
			live:   railpackLive,
			change: Change{Path: pathDockerfile, After: locofile.DefaultDockerfile},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			live := Service{
				Name:           webService,
				Partial:        testPartial,
				Built:          true,
				RunningRegions: []string{testRegion},
				State:          tc.live,
			}
			op := onlyOperation(t, compute(t, input(map[string]locofile.Service{webService: tc.file}, live)))
			if op.Kind != KindUpdate || !op.NeedsDeploy || !reflect.DeepEqual(op.Changes, []Change{tc.change}) {
				t.Fatalf("operation = %+v, want an update of %v that needs a deploy", op, tc.change)
			}
		})
	}
}

func TestUnchangedRailpackServicePlansNothing(t *testing.T) {
	service := fileService()
	service.Dockerfile = ""
	state := liveState()
	state.Dockerfile = ""
	live := Service{
		Name: webService, Partial: testPartial, Built: true, RunningRegions: []string{testRegion}, State: state,
	}
	plan := compute(t, input(map[string]locofile.Service{webService: service}, live))
	if len(plan.Operations) != 0 || len(plan.Errors) != 0 {
		t.Fatalf("plan = %+v, want no operations", plan)
	}
}

func TestImageServiceIsPinnedToTheDigestAndNeedsNoDeploy(t *testing.T) {
	service := fileService()
	service.Dockerfile = ""
	service.Image = testImage
	op := onlyOperation(t, compute(t, input(map[string]locofile.Service{workerService: service})))
	if op.Kind != KindCreate || op.NeedsDeploy {
		t.Fatalf("operation = %+v, want a create that needs no deploy", op)
	}
	want := Change{Path: "image", After: testPinned}
	if !slices.Contains(op.Changes, want) {
		t.Fatalf("changes = %v, want %v", op.Changes, want)
	}
}

func TestUnresolvedImageIsAnError(t *testing.T) {
	service := fileService()
	service.Dockerfile = ""
	service.Image = testImage
	in := input(map[string]locofile.Service{workerService: service})
	in.Images[testImage] = ImageResult{Err: errors.New("manifest unknown")}
	planErr := onlyError(t, compute(t, in), ErrImageUnresolved)
	if planErr.Service != workerService || planErr.Path != "image" {
		t.Fatalf("error = %+v, want worker image", planErr)
	}
}

func TestImageWithoutAResolutionBreaksTheContract(t *testing.T) {
	service := fileService()
	service.Dockerfile = ""
	service.Image = "ghcr.io/acme/other:1"
	_, err := Compute(input(map[string]locofile.Service{workerService: service}))
	if !errors.Is(err, ErrImageNotResolved) {
		t.Fatalf("Compute = %v, want %v", err, ErrImageNotResolved)
	}
}

func TestUnknownRegionIsAnError(t *testing.T) {
	service := fileService()
	service.Regions["mars-1"] = service.Regions[testRegion]
	planErr := onlyError(t, compute(t, input(map[string]locofile.Service{webService: service})), ErrUnknownRegion)
	if planErr.Path != "regions.mars-1" {
		t.Fatalf("error path = %q, want regions.mars-1", planErr.Path)
	}
}

func TestInvalidDesiredValuesAreFieldErrors(t *testing.T) {
	cases := map[string]struct {
		change func(*locofile.Service)
		path   string
	}{
		"unparsable cpu": {func(s *locofile.Service) {
			region := s.Regions[testRegion]
			region.CPU = "invalid"
			s.Regions[testRegion] = region
		}, testRegionPath},
		"memory above the limit": {func(s *locofile.Service) {
			region := s.Regions[testRegion]
			region.Memory = "64Gi"
			s.Regions[testRegion] = region
		}, testRegionPath},
		"too many replicas": {func(s *locofile.Service) {
			high := int32(11)
			s.Regions[testRegion].Replicas.Max = &high
		}, testRegionPath},
		"autoscaling target above 100": {func(s *locofile.Service) {
			region := s.Regions[testRegion]
			target := int32(150)
			region.Autoscaling = &locofile.Autoscaling{CPUTarget: &target}
			s.Regions[testRegion] = region
		}, testRegionPath},
		"port zero": {func(s *locofile.Service) {
			port := int32(0)
			s.Port = &port
		}, "port"},
		"health timeout above the limit": {func(s *locofile.Service) {
			timeout := int32(61)
			s.Health = &locofile.Health{Timeout: &timeout}
		}, "health"},
		"relative path prefix": {func(s *locofile.Service) {
			s.Routing = &locofile.Routing{PathPrefix: "relative"}
		}, "routing"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			service := fileService()
			tc.change(&service)
			plan := compute(t, input(map[string]locofile.Service{webService: service}))
			if len(plan.Operations) != 0 {
				t.Fatalf("operations = %v, want none", plan.Operations)
			}
			if len(plan.Errors) != 1 {
				t.Fatalf("errors = %v, want one", plan.Errors)
			}
			planErr := plan.Errors[0]
			if planErr.Service != webService || planErr.Path != tc.path {
				t.Fatalf("error = %+v, want %s at %s", planErr, webService, tc.path)
			}
		})
	}
}

func TestCustomDomainIsAnError(t *testing.T) {
	service := fileService()
	service.Domains = []string{"www.acme.dev"}
	in := input(map[string]locofile.Service{webService: service})
	planErr := onlyError(t, compute(t, in), appdomain.ErrCustomDomain)
	wantMessage := "domain is not under an app domain any cluster serves: www.acme.dev"
	if planErr.Path != "domains" || planErr.Err.Error() != wantMessage {
		t.Fatalf("error = %+v, want the custom domain", planErr)
	}
}

func TestMoreThanOneDomainIsAnError(t *testing.T) {
	service := fileService()
	service.Domains = []string{appDomain, "api." + testAppDomain}
	in := input(map[string]locofile.Service{webService: service})
	planErr := onlyError(t, compute(t, in), ErrTooManyDomains)
	if planErr.Service != webService || planErr.Path != pathDomains {
		t.Fatalf("error = %+v, want %s at domains", planErr, webService)
	}
}

func TestDomainMustBeServedByEveryClusterTheServiceDeploysTo(t *testing.T) {
	const otherRegion = "us-va-1"
	service := fileService()
	service.Regions = map[string]locofile.Region{
		testRegion:  service.Regions[testRegion],
		otherRegion: service.Regions[testRegion],
	}
	missing := appdomain.Cluster{Name: "cluster-eu", Region: otherRegion, Domains: []string{"other.test"}}
	in := input(map[string]locofile.Service{webService: service})
	in.Clusters = []appdomain.Cluster{testCluster(testRegion), missing}
	planErr := onlyError(t, compute(t, in), appdomain.ErrDomainNotServed)
	wantMessage := "a cluster the service deploys to does not serve the domain: " +
		appDomain + " is under " + testAppDomain + ", which cluster-eu (us-va-1) does not serve"
	if planErr.Path != pathDomains || planErr.Err.Error() != wantMessage {
		t.Fatalf("error = %+v, want %q", planErr, wantMessage)
	}
}

func TestDomainServedOnlyInARegionTheServiceSkipsIsAllowed(t *testing.T) {
	missing := appdomain.Cluster{Name: "cluster-eu", Region: "us-va-1"}
	in := input(map[string]locofile.Service{webService: fileService()})
	in.Clusters = append(in.Clusters, missing)
	if plan := compute(t, in); len(plan.Errors) > 0 {
		t.Fatalf("errors = %v, want none for a region the service does not use", plan.Errors)
	}
}

func TestDomainNoClusterServesIsACustomDomain(t *testing.T) {
	in := input(map[string]locofile.Service{webService: fileService()})
	in.Clusters = []appdomain.Cluster{{Name: "cluster-bare", Region: testRegion}}
	onlyError(t, compute(t, in), appdomain.ErrCustomDomain)
}

func TestDomainMoreThanOneLabelUnderAnAppDomainIsAnError(t *testing.T) {
	service := fileService()
	service.Domains = []string{"api.stage.example.com"}
	in := input(map[string]locofile.Service{webService: service})
	planErr := onlyError(t, compute(t, in), appdomain.ErrNotSingleLabel)
	if planErr.Path != pathDomains {
		t.Fatalf("error = %+v, want it at domains", planErr)
	}
}

func TestUnknownEnvironmentIsAnError(t *testing.T) {
	in := input(map[string]locofile.Service{webService: fileService()})
	in.FileEnvironments = []string{"prod", "qa"}
	planErr := onlyError(t, compute(t, in), ErrUnknownEnvironment)
	if planErr.Path != "environments.qa" || planErr.Service != "" {
		t.Fatalf("error = %+v, want environments.qa on the file", planErr)
	}
}

func TestUnknownSecretReferenceIsAnErrorAtTheVariable(t *testing.T) {
	service := fileService()
	service.Env[sessionSecret] = secretRef(sessionSecret)
	in := input(map[string]locofile.Service{webService: service})
	in.References.Secrets = map[string]bool{apiKeySecret: true}
	planErr := onlyError(t, compute(t, in), varref.ErrUnknownSecret)
	if planErr.Service != webService || planErr.Path != pathEnv+"."+sessionSecret {
		t.Fatalf("error = %+v, want web's env.%s", planErr, sessionSecret)
	}
}

func TestReferenceToAnotherFileServiceResolves(t *testing.T) {
	web := fileService()
	web.Env["API_URL"] = "${{ " + apiService + "." + varref.PrivateURL + " }}"
	web.Env["DATABASE_URL"] = "postgres://u:" + secretRef(sessionSecret) + "@db"
	in := input(map[string]locofile.Service{webService: web, apiService: fileService()})
	in.References.Secrets = map[string]bool{sessionSecret: true}
	plan := compute(t, in)
	if len(plan.Errors) != 0 {
		t.Fatalf("errors = %v, want none", plan.Errors)
	}
	resolved := plan.Resolved[webService]
	if got := resolved.Plain["API_URL"]; got != "http://api:3000" {
		t.Fatalf("API_URL = %q, want api's private url", got)
	}
	if got := resolved.Secret["DATABASE_URL"]; got != web.Env["DATABASE_URL"] {
		t.Fatalf("DATABASE_URL = %q, want the secret template", got)
	}
}

func TestSecretsOverThePlacementLimitAreAnError(t *testing.T) {
	service := fileService()
	service.Env[sessionSecret] = secretRef(sessionSecret)
	service.Env[apiKeySecret] = secretRef(apiKeySecret)
	in := input(map[string]locofile.Service{webService: service})
	in.References.Secrets = map[string]bool{sessionSecret: true, apiKeySecret: true}
	half := in.MaxSecretBytes / 2
	in.SecretSizes = map[string]int64{sessionSecret: half, apiKeySecret: half}
	planErr := onlyError(t, compute(t, in), ErrSecretsTooLarge)
	if planErr.Service != webService || planErr.Path != pathEnv {
		t.Fatalf("error = %+v, want web's env over the limit", planErr)
	}

	in.SecretSizes[apiKeySecret] = half - int64(len(sessionSecret)+len(apiKeySecret))
	if plan := compute(t, in); len(plan.Errors) != 0 {
		t.Fatalf("errors at the limit = %v, want none", plan.Errors)
	}
}

func TestVariablesOverTheTotalLimitAreOneErrorOnTheService(t *testing.T) {
	service := fileService()
	for _, name := range []string{"A", "B", "C", "D"} {
		service.Env[name] = strings.Repeat("v", varref.MaxValueBytes)
	}
	in := input(map[string]locofile.Service{webService: service})
	planErr := onlyError(t, compute(t, in), varref.ErrTotalTooLarge)
	if planErr.Service != webService || planErr.Path != pathEnv {
		t.Fatalf("error = %+v, want web's env over the limit", planErr)
	}
}

func TestAServiceWithTooManyVariablesHasOneErrorAndStillAnswersReferences(t *testing.T) {
	api := fileService()
	for i := range 101 {
		api.Env["V"+strconv.Itoa(i)] = secretRef("MISSING")
	}
	api.Env["MODE"] = "release"
	web := fileService()
	web.Env["API_MODE"] = "${{ " + apiService + ".MODE }}"
	plan := compute(t, input(map[string]locofile.Service{webService: web, apiService: api}))
	if len(plan.Errors) != 1 || plan.Errors[0].Service != apiService || plan.Errors[0].Path != pathEnv {
		t.Fatalf("errors = %v, want one on the env of %s", plan.Errors, apiService)
	}
}

func secretRef(name string) string {
	return "${{ secrets." + name + " }}"
}

func TestDisabledRunningServiceIsADestructiveStop(t *testing.T) {
	live := Service{
		Name:           webService,
		Partial:        testPartial,
		Built:          true,
		RunningRegions: []string{testRegion},
		State:          liveState(),
	}
	in := input(map[string]locofile.Service{}, live)
	in.Disabled = map[string]resourcev1.ResourceType{webService: resourcev1.ResourceType_RESOURCE_TYPE_SERVICE}
	op := onlyOperation(t, compute(t, in))
	if op.Kind != KindUpdate || !op.Destructive || op.NeedsDeploy {
		t.Fatalf("operation = %+v, want a destructive update", op)
	}
	if want := []Change{disabledChange}; !reflect.DeepEqual(want, op.Changes) {
		t.Fatalf("changes = %v, want %v", op.Changes, want)
	}
}

func TestDisabledStoppedServiceIsNotAnOperation(t *testing.T) {
	live := Service{Name: webService, Partial: testPartial, Built: true, State: liveState()}
	in := input(map[string]locofile.Service{}, live)
	in.Disabled = map[string]resourcev1.ResourceType{webService: resourcev1.ResourceType_RESOURCE_TYPE_SERVICE}
	plan := compute(t, in)
	if len(plan.Operations) != 0 || len(plan.Errors) != 0 {
		t.Fatalf("plan = %+v, want nothing for a disabled service that is not running", plan)
	}
}

func TestStoppedServiceInTheFileIsEnabledAgain(t *testing.T) {
	cases := map[string]struct {
		built           bool
		wantNeedsDeploy bool
	}{
		"built":   {built: true, wantNeedsDeploy: false},
		"unbuilt": {built: false, wantNeedsDeploy: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			live := Service{Name: webService, Partial: testPartial, Built: tc.built, State: liveState()}
			op := onlyOperation(t, compute(t, input(map[string]locofile.Service{webService: fileService()}, live)))
			if op.Kind != KindUpdate || op.Destructive || op.NeedsDeploy != tc.wantNeedsDeploy {
				t.Fatalf("operation = %+v, want an update with needs_deploy %v", op, tc.wantNeedsDeploy)
			}
			if want := []Change{enabledChange}; !reflect.DeepEqual(want, op.Changes) {
				t.Fatalf("changes = %v, want %v", op.Changes, want)
			}
		})
	}
}

func TestOperationsAreSortedByServiceName(t *testing.T) {
	services := map[string]locofile.Service{webService: fileService(), apiService: fileService()}
	live := Service{
		Name:           oldService,
		Partial:        testPartial,
		Built:          true,
		RunningRegions: []string{testRegion},
		State:          liveState(),
	}
	plan := compute(t, input(services, live))
	names := make([]string, 0, len(plan.Operations))
	for _, op := range plan.Operations {
		names = append(names, op.Service)
	}
	want := []string{apiService, oldService, webService}
	if !reflect.DeepEqual(want, names) {
		t.Fatalf("order = %v, want %v", names, want)
	}
}

func TestPlanAcceptsEnabledAutoscaling(t *testing.T) {
	service := fileService()
	region := service.Regions[testRegion]
	region.Autoscaling = &locofile.Autoscaling{CPUTarget: new(int32(70))}
	service.Regions[testRegion] = region
	plan := compute(t, input(map[string]locofile.Service{webService: service}))
	if len(plan.Errors) != 0 {
		t.Fatalf("plan errors: %v", plan.Errors)
	}
}

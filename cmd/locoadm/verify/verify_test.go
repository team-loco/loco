package verify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	"github.com/team-loco/loco/cmd/internal/host"
	"github.com/team-loco/loco/cmd/internal/keychain"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	"github.com/team-loco/loco/gen/go/loco/config/v1/configv1connect"
	domainv1 "github.com/team-loco/loco/gen/go/loco/domain/v1"
	"github.com/team-loco/loco/gen/go/loco/domain/v1/domainv1connect"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	"github.com/team-loco/loco/gen/go/loco/environment/v1/environmentv1connect"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/gen/go/loco/resource/v1/resourcev1connect"
)

const (
	testBearer      = "fixture-org-bearer"
	testEnvironment = "fixture-environment"
	testRegion      = "us-ca-1"
	testAppDomain   = "apps.example.com"
	testWorker      = "worker-1"
)

// deployerAPI serves only the reads an organization token can make.
type deployerAPI struct {
	configv1connect.UnimplementedConfigServiceHandler
	domainv1connect.UnimplementedDomainServiceHandler
	environmentv1connect.UnimplementedEnvironmentServiceHandler
	resourcev1connect.UnimplementedResourceServiceHandler
	offline       bool
	reachedDeploy bool
}

func (*deployerAPI) GetEnvironment(
	context.Context, *environmentv1.GetEnvironmentRequest,
) (*environmentv1.GetEnvironmentResponse, error) {
	return &environmentv1.GetEnvironmentResponse{
		Environment: &environmentv1.Environment{Id: testEnvironment, WorkspaceId: "fixture-workspace"},
	}, nil
}

func (api *deployerAPI) ListRegions(
	_ context.Context, request *resourcev1.ListRegionsRequest,
) (*resourcev1.ListRegionsResponse, error) {
	if request.GetEnvironmentId() != testEnvironment {
		return nil, connect.NewError(connect.CodeNotFound, "environment not found")
	}
	availability := resourcev1.RegionAvailability_REGION_AVAILABILITY_AVAILABLE
	if api.offline {
		availability = resourcev1.RegionAvailability_REGION_AVAILABILITY_OFFLINE
	}
	return &resourcev1.ListRegionsResponse{Regions: []*resourcev1.RegionInfo{{
		Region:       testRegion,
		HealthStatus: "healthy",
		Availability: availability,
		Cluster:      &resourcev1.RegionCluster{Id: "fixture-cluster", Name: testWorker, Builds: true},
	}}}, nil
}

func (*deployerAPI) ListAppDomains(
	context.Context, *domainv1.ListAppDomainsRequest,
) (*domainv1.ListAppDomainsResponse, error) {
	return &domainv1.ListAppDomainsResponse{
		AppDomains: []*domainv1.AppDomain{{Domain: testAppDomain, Regions: []string{testRegion}}},
	}, nil
}

// GetConfig is the first call of the deploy; the test stops there.
func (api *deployerAPI) GetConfig(
	context.Context, *configv1.GetConfigRequest,
) (*configv1.GetConfigResponse, error) {
	api.reachedDeploy = true
	return nil, connect.NewError(connect.CodeUnavailable, "fixture stops before deploying")
}

// tokenOnlyAPI serves api at LOCO_HOST with LOCO_TOKEN set and no stored login.
func tokenOnlyAPI(t *testing.T, api *deployerAPI) {
	t.Helper()
	server := connect.NewServer()
	configv1connect.RegisterConfigServiceHandler(server, api)
	domainv1connect.RegisterDomainServiceHandler(server, api)
	environmentv1connect.RegisterEnvironmentServiceHandler(server, api)
	resourcev1connect.RegisterResourceServiceHandler(server, api)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testBearer {
			http.Error(w, "unauthenticated", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(endpoint.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv(keychain.StoreEnvVar, "file")
	t.Setenv(host.LocoHostEnv, endpoint.URL)
	t.Setenv("LOCO_TOKEN", testBearer)
}

func runVerify(t *testing.T, worker string) error {
	t.Helper()
	cmd := Command()
	cmd.SetArgs([]string{"--worker", worker, "--environment", testEnvironment})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	return cmd.ExecuteContext(t.Context())
}

func TestVerifyWithAnAPITokenReachesTheWorker(t *testing.T) {
	api := &deployerAPI{}
	tokenOnlyAPI(t, api)
	if err := runVerify(t, testWorker); err == nil || !api.reachedDeploy {
		t.Fatalf("verify = %v, reached deploy = %t; want the token to reach the deploy", err, api.reachedDeploy)
	}
}

func TestVerifyRefusesAWorkerTheEnvironmentDoesNotDeployTo(t *testing.T) {
	api := &deployerAPI{}
	tokenOnlyAPI(t, api)
	err := runVerify(t, "other-worker")
	want := "verification requires a build-enabled worker that the environment deploys to"
	if err == nil || err.Error() != want || api.reachedDeploy {
		t.Fatalf("verify = %v, reached deploy = %t; want %q before deploying", err, api.reachedDeploy, want)
	}
}

func TestVerifyRefusesAnOfflineWorker(t *testing.T) {
	api := &deployerAPI{offline: true}
	tokenOnlyAPI(t, api)
	err := runVerify(t, testWorker)
	want := "the worker is not available: it is offline or not healthy"
	if err == nil || err.Error() != want || api.reachedDeploy {
		t.Fatalf("verify = %v, reached deploy = %t; want %q before deploying", err, api.reachedDeploy, want)
	}
}

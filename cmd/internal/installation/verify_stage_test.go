package installation

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	"github.com/team-loco/loco/gen/go/loco/build/v1/buildv1connect"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/gen/go/loco/observability/v1/observabilityv1connect"
	"github.com/team-loco/loco/internal/rpc"
)

const verificationStageCanary = "private-provider-credential-canary"

type rejectedVerificationAPI struct {
	buildv1connect.UnimplementedBuildServiceHandler
	observabilityv1connect.UnimplementedObservabilityServiceHandler
}

func (*rejectedVerificationAPI) GetBuild(context.Context, *buildv1.GetBuildRequest) (*buildv1.GetBuildResponse, error) {
	return nil, connect.NewError(connect.CodeInternal, verificationStageCanary)
}

func (*rejectedVerificationAPI) QueryLogs(
	context.Context, *observabilityv1.QueryLogsRequest,
) (*observabilityv1.QueryLogsResponse, error) {
	return nil, connect.NewError(connect.CodeInternal, verificationStageCanary)
}

func TestVerificationRPCFailuresIdentifyStageWithoutProviderOutput(t *testing.T) {
	server := connect.NewServer()
	api := &rejectedVerificationAPI{}
	buildv1connect.RegisterBuildServiceHandler(server, api)
	observabilityv1connect.RegisterObservabilityServiceHandler(server, api)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	endpoint := httptest.NewServer(mux)
	defer endpoint.Close()
	clients := rpc.ForHost(endpoint.URL, "fixture-token")
	for _, tc := range []struct {
		name, want string
		run        func() error
	}{
		{"build", "verify source build: installation source verification failed", func() error {
			return verificationBuild(t.Context(), clients, "fixture-build")
		}},
		{"logs", "verify application logs: installation source verification failed", func() error {
			request := &observabilityv1.QueryLogsRequest{Params: &observabilityv1.QueryLogsParams{}}
			return verificationLogs(t.Context(), clients, request, "fixture-marker")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run()
			if !errors.Is(err, errVerification) || err.Error() != tc.want {
				t.Fatalf("missing fixed verification stage: %v", err)
			}
		})
	}
}

func TestVerificationHTTPSFailureIdentifiesStageWithoutResponse(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := io.WriteString(w, verificationStageCanary); err != nil {
			t.Error(err)
		}
		cancel()
	}))
	defer endpoint.Close()
	err := verificationProbe(
		ctx, endpoint.Client(), endpoint.URL+"/"+verificationStageCanary, "private-expected-marker",
	)
	if !errors.Is(err, errVerification) || err.Error() != "verify HTTPS: installation source verification failed" {
		t.Fatalf("missing fixed HTTPS stage: %v", err)
	}
}

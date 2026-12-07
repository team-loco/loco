package rpc_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	"github.com/team-loco/loco/gen/go/loco/config/v1/configv1connect"
	"github.com/team-loco/loco/internal/rpc"
)

const testRequestID = "req-123"

type recordingConfigServer struct {
	configv1connect.UnimplementedConfigServiceHandler
	requestID string
}

func (s *recordingConfigServer) GetConfig(
	ctx context.Context,
	_ *configv1.GetConfigRequest,
) (*configv1.GetConfigResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	s.requestID = info.RequestHeader().Get(rpc.RequestIDHeader)
	return &configv1.GetConfigResponse{}, nil
}

func TestCallForwardsContextRequestID(t *testing.T) {
	recorder := &recordingConfigServer{}
	server := connect.NewServer()
	configv1connect.RegisterConfigServiceHandler(server, recorder)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := rpc.WithRequestID(t.Context(), testRequestID)
	clients := rpc.NewHTTPClients(srv.Client(), srv.URL, "")
	if _, err := clients.Config.GetConfig(ctx, &configv1.GetConfigRequest{}); err != nil {
		t.Fatal(err)
	}
	if recorder.requestID != testRequestID {
		t.Fatalf("server saw request ID %q, want %q", recorder.requestID, testRequestID)
	}
}

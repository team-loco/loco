package rpc_test

import (
	"context"
	"errors"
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
	err       error
}

func (s *recordingConfigServer) GetConfig(
	ctx context.Context,
	_ *configv1.GetConfigRequest,
) (*configv1.GetConfigResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	s.requestID = info.RequestHeader().Get(rpc.RequestIDHeader)
	info.ResponseHeader().Set(rpc.RequestIDHeader, testRequestID)
	return &configv1.GetConfigResponse{}, s.err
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

func TestOnlyACallTheAPIDidNotAnswerIsUnreachable(t *testing.T) {
	server := connect.NewServer()
	configv1connect.RegisterConfigServiceHandler(server, &recordingConfigServer{
		err: connect.NewError(connect.CodeUnavailable, "the log store is down"),
	})
	api := http.NewServeMux()
	connecthttp.Mount(api, server)
	proxy := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no healthy upstream", http.StatusServiceUnavailable)
	})
	dropped := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	for name, test := range map[string]struct {
		handler     http.Handler
		unreachable bool
	}{
		"the API answers that something is down": {api, false},
		"a proxy answers for the API":            {proxy, true},
		"the connection drops":                   {dropped, true},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(test.handler)
			t.Cleanup(srv.Close)
			clients := rpc.NewHTTPClients(srv.Client(), srv.URL, "")
			_, err := clients.Config.GetConfig(t.Context(), &configv1.GetConfigRequest{})
			if connect.CodeOf(err) != connect.CodeUnavailable ||
				errors.Is(err, rpc.ErrUnreachable) != test.unreachable {
				t.Fatalf("GetConfig = %v, want unavailable with ErrUnreachable %t", err, test.unreachable)
			}
		})
	}
}

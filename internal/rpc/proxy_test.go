package rpc_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	"github.com/team-loco/loco/gen/go/loco/config/v1/configv1connect"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
	"github.com/team-loco/loco/gen/go/loco/event/v1/eventv1connect"
	"github.com/team-loco/loco/internal/rpc"
)

const (
	// proxiedHost resolves nowhere, so only the proxy reaches it.
	proxiedHost  = "api.invalid"
	proxiedCAEnv = "LOCO_TEST_PROXIED_CA"
)

// proxiedAPI sends a stream's second message once a unary call arrives.
type proxiedAPI struct {
	configv1connect.UnimplementedConfigServiceHandler
	eventv1connect.UnimplementedEventServiceHandler
	called chan struct{}
	once   sync.Once
}

func (a *proxiedAPI) GetConfig(context.Context, *configv1.GetConfigRequest) (*configv1.GetConfigResponse, error) {
	a.once.Do(func() { close(a.called) })
	return &configv1.GetConfigResponse{}, nil
}

func (a *proxiedAPI) StreamEvents(
	ctx context.Context,
	_ *eventv1.StreamEventsRequest,
	stream eventv1connect.EventServiceStreamEventsServerStream,
) error {
	if err := stream.Send(&eventv1.StreamEventsResponse{Cursor: "first"}); err != nil {
		return err
	}
	select {
	case <-a.called:
		return stream.Send(&eventv1.StreamEventsResponse{Cursor: "second"})
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestCallsAndStreamsGoThroughTheConfiguredProxy(t *testing.T) {
	server := connect.NewServer()
	api := &proxiedAPI{called: make(chan struct{})}
	configv1connect.RegisterConfigServiceHandler(server, api)
	eventv1connect.RegisterEventServiceHandler(server, api)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	var otherProtocols atomic.Int32
	endpoint := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			otherProtocols.Add(1)
		}
		mux.ServeHTTP(w, r)
	}))
	endpoint.EnableHTTP2 = true
	endpoint.StartTLS()
	defer endpoint.Close()
	var tunnels atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != proxiedHost+":443" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		tunnels.Add(1)
		tunnel(t, w, endpoint.Listener.Addr().String())
	}))
	defer proxy.Close()

	// http.ProxyFromEnvironment reads the environment once per process.
	//nolint:gosec // the test binary runs itself
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestProxiedClient$", "-test.v")
	child.Env = append(os.Environ(), "HTTPS_PROXY="+proxy.URL, "NO_PROXY=", "no_proxy=", proxiedCAEnv+"="+string(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: endpoint.Certificate().Raw}),
	))
	if output, err := child.CombinedOutput(); err != nil {
		t.Fatalf("proxied client: %v\n%s", err, output)
	}
	if tunnels.Load() == 0 {
		t.Fatal("no request reached the proxy")
	}
	if count := otherProtocols.Load(); count != 0 {
		t.Fatalf("%d requests did not use HTTP/2", count)
	}
}

// TestProxiedClient is the child process of TestCallsAndStreamsGoThroughTheConfiguredProxy.
func TestProxiedClient(t *testing.T) {
	ca := os.Getenv(proxiedCAEnv)
	if ca == "" {
		t.Skip("runs as a child process")
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(ca))
	client := rpc.NewHTTPClient()
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport is %T", client.Transport)
	}
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, ServerName: "example.com", MinVersion: tls.VersionTLS12}
	clients := rpc.NewHTTPClients(client, "https://"+proxiedHost, "")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	stream, err := clients.Event.StreamEvents(ctx, &eventv1.StreamEventsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if _, err = stream.Receive(); err != nil {
		t.Fatalf("first message: %v", err)
	}
	if _, err = clients.Config.GetConfig(ctx, &configv1.GetConfigRequest{}); err != nil {
		t.Fatalf("unary call: %v", err)
	}
	if _, err = stream.Receive(); err != nil {
		t.Fatalf("second message: %v", err)
	}
}

// tunnel answers a CONNECT request and relays bytes to address until either side closes.
func tunnel(t *testing.T, w http.ResponseWriter, address string) {
	t.Helper()
	upstream, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", address)
	if err != nil {
		t.Error(err)
		return
	}
	defer upstream.Close()
	w.WriteHeader(http.StatusOK)
	downstream, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		t.Error(err)
		return
	}
	defer downstream.Close()
	go func() {
		//nolint:errcheck // the tunnel ends when either side closes
		_, _ = io.Copy(upstream, buffered)
	}()
	//nolint:errcheck // the tunnel ends when either side closes
	_, _ = io.Copy(downstream, upstream)
}

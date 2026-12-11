package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	"github.com/team-loco/loco/gen/go/loco/agent/v1/agentv1connect"
)

const (
	testPingAfter   = 100 * time.Millisecond
	testPingTimeout = 100 * time.Millisecond
)

type silentSyncServer struct {
	agentv1connect.UnimplementedAgentServiceHandler
	opened chan struct{}
}

func (s *silentSyncServer) Sync(ctx context.Context, stream agentv1connect.AgentServiceSyncServerStream) error {
	if _, err := stream.Receive(); err != nil {
		return err
	}
	close(s.opened)
	<-ctx.Done()
	return ctx.Err()
}

// blackHole forwards TCP between a client and target until stalled, then drops every byte both ways
// while keeping both connections open, as a dead NAT or load balancer does.
type blackHole struct {
	listener net.Listener
	target   string
	stalled  atomic.Bool
}

func (b *blackHole) serve(ctx context.Context) {
	var dialer net.Dialer
	for {
		downstream, err := b.listener.Accept()
		if err != nil {
			return
		}
		upstream, err := dialer.DialContext(ctx, "tcp", b.target)
		if err != nil {
			if closeErr := downstream.Close(); closeErr != nil {
				return
			}
			continue
		}
		go b.pipe(upstream, downstream)
		go b.pipe(downstream, upstream)
	}
}

func (b *blackHole) pipe(to io.WriteCloser, from io.ReadCloser) {
	defer func() { _ = to.Close() }()
	defer func() { _ = from.Close() }()
	buf := make([]byte, 32<<10)
	for {
		n, err := from.Read(buf)
		if err != nil {
			return
		}
		if b.stalled.Load() {
			continue
		}
		if _, err := to.Write(buf[:n]); err != nil {
			return
		}
	}
}

func TestControlPlaneTransportEndsAStreamOnASilentConnection(t *testing.T) {
	handler := &silentSyncServer{opened: make(chan struct{})}
	mux := http.NewServeMux()
	server := connect.NewServer()
	agentv1connect.RegisterAgentServiceHandler(server, handler)
	connecthttp.Mount(mux, server)
	backend := httptest.NewUnstartedServer(mux)
	backend.Config.Protocols = new(http.Protocols)
	backend.Config.Protocols.SetUnencryptedHTTP2(true)
	backend.Start()
	// The proxy may be dropping frames, so close the server's side of the connections first.
	t.Cleanup(func() { backend.CloseClientConnections(); backend.Close() })
	var listen net.ListenConfig
	proxyListener, err := listen.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := proxyListener.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	proxy := &blackHole{listener: proxyListener, target: backend.Listener.Addr().String()}
	go proxy.serve(t.Context())

	url := "http://" + proxyListener.Addr().String()
	transport := controlPlaneTransport(url, testPingAfter, testPingTimeout)
	t.Cleanup(transport.CloseIdleConnections)
	client := agentv1connect.NewAgentServiceClient(
		connect.NewClient(connecthttp.NewTransport(&http.Client{Transport: transport}, url)),
	)
	stream, err := client.Sync(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&agentv1.SyncRequest{}); err != nil {
		t.Fatal(err)
	}
	<-handler.opened
	// Pings flow while the path is healthy, so the stream survives several ping intervals.
	time.Sleep(5 * testPingAfter)
	proxy.stalled.Store(true)
	stalled := time.Now()
	received := make(chan error, 1)
	go func() {
		_, err := stream.Receive()
		received <- err
	}()
	select {
	case err := <-received:
		if err == nil || errors.Is(err, context.Canceled) {
			t.Fatalf("stream ended with %v, want a closed connection", err)
		}
		t.Logf("stream ended %s after the path went silent: %v", time.Since(stalled).Round(time.Millisecond), err)
	case <-time.After(5 * time.Second):
		t.Fatal("the stream stayed open on a silent connection")
	}
}

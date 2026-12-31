package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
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

// echoSyncServer answers each message with the name the client asked TLS for and the Host it sent.
type echoSyncServer struct {
	agentv1connect.UnimplementedAgentServiceHandler
}

type requestNames struct{}

func (echoSyncServer) Sync(ctx context.Context, stream agentv1connect.AgentServiceSyncServerStream) error {
	names := fmt.Sprint(ctx.Value(requestNames{}))
	for {
		if _, err := stream.Receive(); err != nil {
			return err
		}
		if err := stream.Send(&agentv1.SyncResponse{Message: &agentv1.SyncResponse_Apply{
			Apply: &agentv1.Apply{PlacementId: names},
		}}); err != nil {
			return err
		}
	}
}

func TestControlPlaneAddressKeepsThePublicHostname(t *testing.T) {
	mux := http.NewServeMux()
	server := connect.NewServer()
	agentv1connect.RegisterAgentServiceHandler(server, echoSyncServer{})
	connecthttp.Mount(mux, server)
	backend := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		names := r.TLS.ServerName + " " + r.Host
		mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestNames{}, names)))
	}))
	backend.EnableHTTP2 = true
	backend.Config.ErrorLog = log.New(io.Discard, "", 0)
	backend.StartTLS()
	t.Cleanup(func() { backend.CloseClientConnections(); backend.Close() })
	roots := x509.NewCertPool()
	roots.AddCert(backend.Certificate())

	open := func(t *testing.T, url string) (agentv1connect.AgentServiceSyncClientStream, error) {
		t.Helper()
		transport := controlPlaneTransport(url, backend.Listener.Addr().String(), testPingAfter, testPingTimeout)
		transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
		t.Cleanup(transport.CloseIdleConnections)
		stream, err := agentv1connect.NewAgentServiceClient(
			connect.NewClient(connecthttp.NewTransport(&http.Client{Transport: transport}, url)),
		).Sync(t.Context())
		if err != nil {
			return stream, err
		}
		return stream, stream.Send(&agentv1.SyncRequest{})
	}

	t.Run("syncs both ways", func(t *testing.T) {
		// The test certificate names example.com, its subdomains and the address the agent connects to.
		stream, err := open(t, "https://api.example.com")
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			response, err := stream.Receive()
			if err != nil {
				t.Fatal(err)
			}
			if names := response.GetApply().GetPlacementId(); names != "api.example.com api.example.com" {
				t.Fatalf("TLS server name and Host = %q, want the public hostname in both", names)
			}
			if err = stream.Send(&agentv1.SyncRequest{}); err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Run("refuses a certificate for another name", func(t *testing.T) {
		stream, err := open(t, "https://api.loco.test")
		// Send reports only io.EOF when the connection fails; Receive has its error.
		if err == nil || errors.Is(err, io.EOF) {
			_, err = stream.Receive()
		}
		if err == nil || !strings.Contains(err.Error(), "not api.loco.test") {
			t.Fatalf("err = %v, want the certificate refused for api.loco.test", err)
		}
	})
}

func TestControlPlaneTransportEndsAStreamOnASilentConnection(t *testing.T) {
	t.Run("cleartext", func(t *testing.T) { checkSilentConnection(t, false) })
	t.Run("TLS at a control plane address", func(t *testing.T) { checkSilentConnection(t, true) })
}

func checkSilentConnection(t *testing.T, atAddress bool) {
	t.Helper()
	handler := &silentSyncServer{opened: make(chan struct{})}
	mux := http.NewServeMux()
	server := connect.NewServer()
	agentv1connect.RegisterAgentServiceHandler(server, handler)
	connecthttp.Mount(mux, server)
	backend := httptest.NewUnstartedServer(mux)
	if atAddress {
		backend.EnableHTTP2 = true
		backend.StartTLS()
	} else {
		backend.Config.Protocols = new(http.Protocols)
		backend.Config.Protocols.SetUnencryptedHTTP2(true)
		backend.Start()
	}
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

	url, address := "http://"+proxyListener.Addr().String(), ""
	if atAddress {
		url, address = "https://api.example.com", proxyListener.Addr().String()
	}
	transport := controlPlaneTransport(url, address, testPingAfter, testPingTimeout)
	if atAddress {
		roots := x509.NewCertPool()
		roots.AddCert(backend.Certificate())
		transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	}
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

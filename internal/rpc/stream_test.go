package rpc

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/stretchr/testify/require"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/gen/go/loco/deployment/v1/deploymentv1connect"
	"github.com/team-loco/loco/internal/rpc/rpctest"
)

type deploymentStream = deploymentv1connect.DeploymentServiceWatchDeploymentServerStream

type deploymentServer struct {
	deploymentv1connect.UnimplementedDeploymentServiceHandler

	stream func(ctx context.Context, stream deploymentStream) error
}

func (s deploymentServer) WatchDeployment(
	ctx context.Context, _ *deploymentv1.WatchDeploymentRequest, stream deploymentStream,
) error {
	return s.stream(ctx, stream)
}

func (s deploymentServer) server() *connect.Server {
	server := connect.NewServer()
	deploymentv1connect.RegisterDeploymentServiceHandler(server, s)
	return server
}

func TestStreamDropped(t *testing.T) {
	for _, test := range []struct {
		name string
		end  func() error
		want bool
	}{
		{"reset", func() error { panic(http.ErrAbortHandler) }, true},
		{"ended by the server", func() error { return nil }, true},
		{"API unavailable", func() error { return connect.NewError(connect.CodeUnavailable, "down") }, true},
		{"API error with the text of a reset", func() error {
			return connect.NewError(connect.CodeInternal, "stream error: stream ID 1; INTERNAL_ERROR; received from peer")
		}, false},
		{"API refusal", func() error { return connect.NewError(connect.CodePermissionDenied, "no") }, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := deploymentServer{stream: func(context.Context, deploymentStream) error { return test.end() }}
			client := deploymentv1connect.NewDeploymentServiceClient(rpctest.HTTP2Client(t, server.server()))
			stream, err := client.WatchDeployment(t.Context(), &deploymentv1.WatchDeploymentRequest{})
			if err == nil {
				_, err = stream.Receive()
			}
			if got := StreamDropped(err); got != test.want {
				t.Fatalf("StreamDropped(%v) = %v, want %v", err, got, test.want)
			}
		})
	}
}

// silentConn discards what the client sends once silent is set, as a dead NAT entry does.
type silentConn struct {
	net.Conn

	silent *atomic.Bool
}

func (c silentConn) Write(p []byte) (int, error) {
	if c.silent.Load() {
		return len(p), nil
	}
	return c.Conn.Write(p)
}

func TestLostConnectionDropsItsStreams(t *testing.T) {
	losses := map[string]func(net.Conn, *atomic.Bool) error{
		"silent": func(_ net.Conn, silent *atomic.Bool) error {
			silent.Store(true)
			return nil
		},
		"read fails": func(conn net.Conn, _ *atomic.Bool) error { return conn.Close() },
	}
	opens := map[string]func(deploymentStream) error{
		"before the response": func(deploymentStream) error { return nil },
		"between events":      func(stream deploymentStream) error { return stream.SendHeaders() },
	}
	for loss, lose := range losses {
		for moment, open := range opens {
			t.Run(loss+" "+moment, func(t *testing.T) { testLostConnection(t, open, lose) })
		}
	}
}

func testLostConnection(t *testing.T, open func(deploymentStream) error, lose func(net.Conn, *atomic.Bool) error) {
	t.Helper()
	server := deploymentServer{stream: func(ctx context.Context, stream deploymentStream) error {
		if err := open(stream); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}}
	srv := rpctest.HTTP2Server(t, server.server())
	const ping = 100 * time.Millisecond
	transport, ok := NewHTTPClient().Transport.(*http.Transport)
	require.True(t, ok)
	transport.HTTP2.SendPingTimeout, transport.HTTP2.PingTimeout = ping, ping
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	var silent atomic.Bool
	dialed := make(chan net.Conn, 1)
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := new(net.Dialer).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		dialed <- conn
		return silentConn{Conn: conn, silent: &silent}, nil
	}
	client := NewHTTPClients(&http.Client{Transport: transport}, srv.URL, "").Deployment
	received := make(chan error, 1)
	go func() {
		stream, err := client.WatchDeployment(t.Context(), &deploymentv1.WatchDeploymentRequest{})
		if err == nil {
			_, err = stream.Receive()
		}
		received <- err
	}()
	select {
	case err := <-received:
		t.Fatalf("the stream ended while pings were answered: %v", err)
	case <-time.After(5 * ping):
	}
	if err := lose(<-dialed, &silent); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-received:
		if !StreamDropped(err) {
			t.Fatalf("StreamDropped(%v) = false, want true", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stream stayed open on a lost connection")
	}
}

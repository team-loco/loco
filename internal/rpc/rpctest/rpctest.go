// Package rpctest serves Connect handlers to tests.
package rpctest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
)

// HTTP2Server serves the handlers of server over HTTP/2 until the test ends. A handler that panics with
// http.ErrAbortHandler resets its stream with INTERNAL_ERROR, as a proxy does that loses its upstream.
func HTTP2Server(t *testing.T, server *connect.Server) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	srv := httptest.NewUnstartedServer(mux)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

// HTTP2Client is a client of the handlers of server over HTTP/2.
func HTTP2Client(t *testing.T, server *connect.Server) *connect.Client {
	t.Helper()
	srv := HTTP2Server(t, server)
	return connect.NewClient(connecthttp.NewTransport(srv.Client(), srv.URL))
}

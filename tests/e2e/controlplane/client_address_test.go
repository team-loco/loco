package controlplane

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/team-loco/loco/internal/rpc"
	"github.com/team-loco/loco/tests/e2e/platform"
)

// checkClientAddress writes secrets through the Gateway with a forged X-Forwarded-For. The audit
// log names the client in the connection's PROXY header, or the connection's own address without one.
//
//nolint:thelper // a step of TestControlPlane
func (cp *controlPlane) checkClientAddress(t *testing.T) {
	for _, tc := range []struct{ secret, proxyHeader, want string }{
		{"PROXY_HEADER", "PROXY TCP4 203.0.113.9 192.0.2.1 40000 80\r\n", "203.0.113.9"},
		{"NO_PROXY_HEADER", "", "127.0.0.1"},
	} {
		body, err := json.Marshal(map[string]any{
			"environmentId": cp.secrets.environment,
			"values":        map[string]string{tc.secret: "value"},
		})
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
			"http://"+cp.values.ControlPlaneHostname+"/loco.secret.v1.SecretService/SetSecrets",
			strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		requestID := platform.RandomHex(16)
		request.Header = bearer(cp.secrets.token)
		request.Header.Set(contentTypeHeader, jsonContent)
		request.Header.Set(rpc.RequestIDHeader, requestID)
		request.Header.Set("X-Forwarded-For", "198.51.100.66")
		cp.sendOnNewConnection(t, tc.proxyHeader, request)

		got := cp.psql(t, "SELECT DISTINCT host(client_ip) FROM audit_log WHERE request_id = '"+requestID+"'")
		if got != tc.want {
			t.Errorf("%s: the audit log names the client %q, want %s", tc.secret, got, tc.want)
		}
	}
}

// sendOnNewConnection opens a connection to the Gateway, writes preamble and then the request.
func (cp *controlPlane) sendOnNewConnection(t *testing.T, preamble string, request *http.Request) {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", strings.TrimPrefix(cp.gateway, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err = conn.SetDeadline(time.Now().Add(requestTimeout)); err != nil {
		t.Fatal(err)
	}
	if _, err = io.WriteString(conn, preamble); err != nil {
		t.Fatal(err)
	}
	if err = request.Write(conn); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("%s: status %d", request.URL.Path, response.StatusCode)
	}
}

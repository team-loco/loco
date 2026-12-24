package controlplane

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/team-loco/loco/internal/rpc"
	"github.com/team-loco/loco/tests/e2e/platform"
)

// checkClientAddress writes secrets through the Gateway with a forged X-Forwarded-For. The audit
// log names the client in the connection's PROXY header. Without one it names the Envoy pod, whose
// address Envoy appends for a loopback connection such as the port-forward's.
//
//nolint:thelper // a step of TestControlPlane
func (cp *controlPlane) checkClientAddress(t *testing.T) {
	envoyIP := c.MustKubectl(t, "-n", cp.namespace, "get", "pods",
		"-l", "gateway.envoyproxy.io/owning-gateway-name="+cp.values.Gateway.Name,
		"-o", "jsonpath={.items[*].status.podIP}")
	for _, tc := range []struct{ secret, proxyHeader, want string }{
		{"PROXY_HEADER", "PROXY TCP4 203.0.113.9 192.0.2.1 40000 80\r\n", "203.0.113.9"},
		{"NO_PROXY_HEADER", "", envoyIP},
	} {
		body, err := json.Marshal(map[string]any{
			"environmentId": cp.secrets.environment,
			"values":        map[string]string{tc.secret: "value"},
		})
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
			cp.gateway+"/loco.secret.v1.SecretService/SetSecrets",
			strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		requestID := platform.RandomHex(16)
		request.Host = cp.values.ControlPlaneHostname
		request.Header = bearer(cp.secrets.token)
		request.Header.Set(contentTypeHeader, jsonContent)
		request.Header.Set(rpc.RequestIDHeader, requestID)
		request.Header.Set("X-Forwarded-For", "198.51.100.66")
		client := http.Client{Timeout: requestTimeout, Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				conn, dialErr := (&net.Dialer{}).DialContext(ctx, network, address)
				if dialErr != nil {
					return nil, dialErr
				}
				_, dialErr = io.WriteString(conn, tc.proxyHeader)
				return conn, dialErr
			},
		}}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if err = response.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("%s: SetSecrets answered %d", tc.secret, response.StatusCode)
		}

		got := cp.psql(t, "SELECT DISTINCT host(client_ip) FROM audit_log WHERE request_id = '"+requestID+"'")
		if got != tc.want {
			t.Errorf("%s: the audit log names the client %q, want %s", tc.secret, got, tc.want)
		}
	}
}

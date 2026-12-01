package auth

import (
	"net/http"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
)

func TestWebCookiesFollowTheAPIOrigin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, host, proto string
		secure            bool
	}{
		{"HTTPS behind the gateway", "api.loco.build", "https", true},
		{"HTTPS on localhost", "localhost:8100", "https", true},
		{"HTTP on localhost", "localhost:8100", "", true},
		{"HTTP on uppercase localhost", "LOCALHOST", "", true},
		{"HTTP on IPv4 loopback", "127.0.0.1:8100", "", true},
		{"HTTP on IPv6 loopback", "[::1]:8100", "", true},
		{"HTTP on a localhost subdomain", "api.loco-dev-1.localhost:8100", "", false},
		{"HTTP forwarded by the gateway", "api.loco-dev-1.localhost:8100", "http", false},
		{"HTTP on a public host", "api.example.test", "", false},
		{"HTTP on a private address", "10.0.0.1:8100", "", false},
		{"no Host", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The dashboard origin is a local-stack one, so only the API origin decides.
			cookies := NewWebCookies("http://localhost:5273", nil)
			_, info := connect.NewClientContext(t.Context())
			if tc.host != "" {
				info.RequestHeader().Set("Host", tc.host)
			}
			if tc.proto != "" {
				info.RequestHeader().Set(forwardedProtoHeader, tc.proto)
			}

			cookies.Set(info, WebLoginCookie, "binding", time.Now().Add(time.Minute), http.SameSiteLaxMode)
			cookie, err := http.ParseSetCookie(info.ResponseHeader().Get("Set-Cookie"))
			if err != nil {
				t.Fatal(err)
			}
			wantName := WebLoginCookie
			if tc.secure {
				wantName = "__Host-" + WebLoginCookie
			}
			if cookie.Name != wantName || cookie.Secure != tc.secure {
				t.Fatalf("cookie %s Secure=%t, want %s Secure=%t", cookie.Name, cookie.Secure, wantName, tc.secure)
			}

			info.RequestHeader().Set("Cookie", cookie.Name+"="+cookie.Value)
			if got := cookies.Read(info.RequestHeader(), WebLoginCookie); got != "binding" {
				t.Fatalf("read back %q, want binding", got)
			}
		})
	}
}

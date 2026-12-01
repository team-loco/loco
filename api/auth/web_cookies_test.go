package auth

import (
	"net/http"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
)

func TestWebCookiesSecure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		webURL string
		secure bool
	}{
		{"https://app.example.test", true},
		{"http://localhost:5173", false},
		{"http://app.example.test", false},
	} {
		t.Run(tc.webURL, func(t *testing.T) {
			t.Parallel()
			cookies := NewWebCookies(tc.webURL, nil)
			for _, name := range []string{WebLoginCookie, WebSessionCookie, WebRefreshCookie} {
				var headers connect.Header
				cookies.Set(&headers, name, "test-value", time.Unix(2_000_000_000, 0), http.SameSiteLaxMode)
				response := http.Response{Header: http.Header{"Set-Cookie": headers.Values("Set-Cookie")}}
				cookie := response.Cookies()[0]
				t.Logf("WEB_URL=%s Set-Cookie: %s", tc.webURL, cookie)
				wantName := name
				if tc.secure {
					wantName = "__Host-" + name
				}
				if cookie.Name != wantName || cookie.Secure != tc.secure {
					t.Fatalf("Set-Cookie = %s, want name %s and Secure=%t", cookie, wantName, tc.secure)
				}
			}
		})
	}
}

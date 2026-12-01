package auth

import (
	"context"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
)

const (
	WebSessionCookie = "loco_session"
	WebRefreshCookie = "loco_refresh"
	WebLoginCookie   = "loco_login"
	httpsScheme      = "https"
	httpScheme       = "http"
	// The chart's gateway sets X-Forwarded-Proto to the scheme the browser used.
	forwardedProtoHeader = "X-Forwarded-Proto"
)

// WebCookies describes the dashboard cookies and the origins permitted to use them.
type WebCookies struct {
	origin         string
	allowedOrigins []string
}

func NewWebCookies(webURL string, allowedOrigins []string) WebCookies {
	u, err := url.Parse(webURL)
	if err != nil {
		return WebCookies{}
	}
	origin := webOrigin(u)
	if origin == "" {
		return WebCookies{}
	}
	return WebCookies{origin: origin, allowedOrigins: allowedOrigins}
}

func webOrigin(u *url.URL) string {
	if u.Hostname() == "" || (u.Scheme != httpsScheme && u.Scheme != httpScheme) {
		return ""
	}
	host := strings.ToLower(u.Host)
	if u.Scheme == httpsScheme && u.Port() == "443" || u.Scheme == httpScheme && u.Port() == "80" {
		host = strings.TrimSuffix(host, ":"+u.Port())
	}
	return u.Scheme + "://" + host
}

func (c WebCookies) Origin() string { return c.origin }

// Read returns the named cookie from request headers that carry the request's Host.
func (WebCookies) Read(headers interface{ Values(string) []string }, name string) string {
	request := http.Request{Header: http.Header{"Cookie": headers.Values("Cookie")}}
	cookies := request.CookiesNamed(cookieName(headers, name))
	if len(cookies) != 1 {
		return ""
	}
	return cookies[0].Value
}

// Set writes a session cookie to the call's response. A zero expiry clears the cookie.
func (WebCookies) Set(info *connect.CallInfo, name, value string, expires time.Time, sameSite http.SameSite) {
	cookie := &http.Cookie{ //nolint:gosec // Browsers drop Secure cookies an HTTP API sets off localhost.
		Name:     cookieName(info.RequestHeader(), name),
		Value:    value,
		Path:     "/",
		Secure:   secureOrigin(info.RequestHeader()),
		HttpOnly: true,
		SameSite: sameSite,
		Expires:  expires,
	}
	if expires.IsZero() {
		cookie.MaxAge = -1
	}
	info.ResponseHeader().Add("Set-Cookie", cookie.String())
}

// AllowsRequest checks for the Connect header and, for requests with an Origin,
// matches that Origin against the configured dashboard origins. Browser GET
// navigations may omit Origin, so a cookie-authenticated GET requires one.
func (c WebCookies) AllowsRequest(ctx context.Context, headers interface{ Values(string) []string }) bool {
	if c.origin == "" {
		return false
	}
	protocolVersions := headers.Values("Connect-Protocol-Version")
	if len(protocolVersions) != 1 || protocolVersions[0] != "1" {
		return false
	}

	server, _ := connecthttp.ServerInfoForContext(ctx)
	origins := headers.Values("Origin")
	switch len(origins) {
	case 0:
		return server.HTTPMethod() == http.MethodPost
	case 1:
		origin := origins[0]
		if !strings.HasPrefix(origin, httpsScheme+"://") && !strings.HasPrefix(origin, httpScheme+"://") {
			return false
		}
		return origin == c.origin || slices.Contains(c.allowedOrigins, origin)
	default:
		return false
	}
}

func cookieName(headers interface{ Values(string) []string }, name string) string {
	if secureOrigin(headers) {
		return "__Host-" + name
	}
	return name
}

// secureOrigin reports whether the browser reached the API at an origin where it keeps Secure
// cookies: over HTTPS, or over HTTP at exactly localhost or a loopback address.
func secureOrigin(headers interface{ Values(string) []string }) bool {
	if slices.Equal(headers.Values(forwardedProtoHeader), []string{httpsScheme}) {
		return true
	}
	hosts := headers.Values("Host")
	if len(hosts) != 1 {
		return false
	}
	hostname := strings.ToLower((&url.URL{Host: hosts[0]}).Hostname())
	ip, err := netip.ParseAddr(hostname)
	return hostname == "localhost" || err == nil && ip.IsLoopback()
}

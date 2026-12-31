// Package weblogin signs a person in to the API as the dashboard does, through Dex's password form.
package weblogin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	authv1 "github.com/team-loco/loco/gen/go/loco/auth/v1"
	"github.com/team-loco/loco/internal/rpc"
)

const providerTimeout = time.Minute

// Errors of the identity provider's pages carry no URL or body, which can hold the sign-in's secrets.
var (
	errProviderURL     = errors.New("the authorization URL is invalid")
	errProviderPage    = errors.New("the identity provider did not serve its sign-in page")
	errProviderRefusal = errors.New("the identity provider refused the sign-in")
	errCookie          = errors.New("the API set an invalid cookie")
)

// Session is a dashboard session.
type Session struct {
	// Clients send the session's cookies.
	Clients *rpc.Clients
	// Login is the API's answer to the completed sign-in.
	Login *authv1.CompleteWebLoginResponse
	// Credentials are the values of the session's cookies.
	Credentials []string
}

// SignIn signs the Dex account in to the API at host.
func SignIn(ctx context.Context, host, email, password string) (*Session, error) {
	anonymous := rpc.ForHost(host, "").Auth
	startCtx, start := connect.NewClientContext(ctx)
	started, err := anonymous.StartWebLogin(startCtx, &authv1.StartWebLoginRequest{})
	if err != nil {
		return nil, fmt.Errorf("start the web sign-in: %w", err)
	}
	binding, err := cookies(start)
	if err != nil {
		return nil, err
	}
	callback, err := submitPassword(ctx, started.GetAuthorizationUrl(), email, password)
	if err != nil {
		return nil, err
	}

	completeCtx, complete := connect.NewClientContext(ctx)
	complete.RequestHeader().Set("Cookie", cookieHeader(binding))
	login, err := anonymous.CompleteWebLogin(completeCtx, &authv1.CompleteWebLoginRequest{CallbackUrl: callback})
	if err != nil {
		return nil, fmt.Errorf("complete the web sign-in: %w", err)
	}
	issued, err := cookies(complete)
	if err != nil {
		return nil, err
	}
	session := &Session{Clients: cookieClients(host, cookieHeader(issued)), Login: login}
	for _, cookie := range issued {
		session.Credentials = append(session.Credentials, cookie.Value)
	}
	return session, nil
}

// submitPassword posts the account to Dex's password form and returns the callback URL Dex redirects to.
func submitPassword(ctx context.Context, authorizationURL, email, password string) (string, error) {
	authorization, err := url.Parse(authorizationURL)
	if err != nil {
		return "", errProviderURL
	}
	// Dex shows a list of connectors when it has several and the request names none.
	query := authorization.Query()
	query.Set("connector_id", "local")
	authorization.RawQuery = query.Encode()

	client := &http.Client{
		Timeout: providerTimeout,
		CheckRedirect: func(next *http.Request, _ []*http.Request) error {
			if next.URL.Host != authorization.Host {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, authorization.String(), nil)
	if err != nil {
		return "", errProviderURL
	}
	page, err := client.Do(request)
	if err != nil {
		return "", errProviderPage
	}
	defer page.Body.Close()
	if page.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: HTTP %d", errProviderPage, page.StatusCode)
	}

	form := url.Values{"login": {email}, "password": {password}}
	request, err = http.NewRequestWithContext(
		ctx, http.MethodPost, page.Request.URL.String(), strings.NewReader(form.Encode()),
	)
	if err != nil {
		return "", errProviderURL
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := client.Do(request)
	if err != nil {
		return "", errProviderRefusal
	}
	defer response.Body.Close()
	callback, err := response.Location()
	if err != nil {
		return "", fmt.Errorf("%w: HTTP %d", errProviderRefusal, response.StatusCode)
	}
	return callback.String(), nil
}

// cookies returns the cookies a call set, without those it cleared.
func cookies(info *connect.CallInfo) ([]*http.Cookie, error) {
	var set []*http.Cookie
	for _, line := range info.ResponseHeader().Values("Set-Cookie") {
		cookie, err := http.ParseSetCookie(line)
		if err != nil {
			return nil, errCookie
		}
		if cookie.Value != "" {
			set = append(set, cookie)
		}
	}
	return set, nil
}

func cookieHeader(set []*http.Cookie) string {
	pairs := make([]string, 0, len(set))
	for _, cookie := range set {
		pairs = append(pairs, cookie.Name+"="+cookie.Value)
	}
	return strings.Join(pairs, "; ")
}

func cookieClients(host, header string) *rpc.Clients {
	withCookies := func(next connect.ClientFunc) connect.ClientFunc {
		return func(ctx context.Context, spec connect.Spec) (connect.ClientStream, error) {
			info, ok := connect.CallInfoForClientContext(ctx)
			if !ok {
				ctx, info = connect.NewClientContext(ctx)
			}
			info.RequestHeader().Set("Cookie", header)
			return next(ctx, spec)
		}
	}
	return rpc.NewClients(connect.NewClient(
		connecthttp.NewTransport(rpc.NewHTTPClient(), host), withCookies, rpc.RequestIDInterceptor,
	))
}

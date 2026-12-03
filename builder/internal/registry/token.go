package registry

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

const (
	tokenRenewDivisor    = 2
	maxTokenAttempts     = 2
	defaultTokenLifetime = 60 * time.Second
)

var (
	errTokenRejected      = errors.New("registry rejected every fresh token")
	errExchangeFailed     = errors.New("token exchange failed")
	errCredentialRejected = errors.New("realm rejected the registry credential")
)

type tokenTransport struct {
	inner     http.RoundTripper
	exchange  http.RoundTripper
	registry  name.Registry
	challenge *transport.Challenge
	auth      authn.Authenticator
	scopes    []string
	now       func() time.Time

	mu      sync.Mutex
	token   string
	renewAt time.Time
}

func (t *tokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != t.registry.RegistryStr() {
		return t.inner.RoundTrip(req)
	}
	ctx := req.Context()
	for attempt := 1; ; attempt++ {
		token, err := t.current(ctx)
		if err != nil {
			return nil, closeUnsent(req, attempt, err)
		}
		out, err := withToken(req, token, attempt)
		if err != nil {
			return nil, err
		}
		resp, err := t.inner.RoundTrip(out)
		if err != nil || resp.StatusCode != http.StatusUnauthorized {
			return resp, err
		}
		t.discard(token)
		if !replayable(req) {
			return resp, nil
		}
		if closeErr := resp.Body.Close(); closeErr != nil {
			return nil, fmt.Errorf("close rejected response: %w", closeErr)
		}
		if attempt == maxTokenAttempts {
			return nil, fmt.Errorf("%s: %w after %d attempts", t.registry, errTokenRejected, attempt)
		}
	}
}

func (t *tokenTransport) current(ctx context.Context) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.token != "" && t.now().Before(t.renewAt) {
		return t.token, nil
	}
	issued := t.now()
	tok, err := transport.Exchange(ctx, t.registry, t.auth, t.exchange, t.scopes, t.challenge)
	if err != nil {
		kind := errExchangeFailed
		if CredentialRejected(err) {
			kind = errCredentialRejected
		}
		return "", fmt.Errorf("%w for %s at %s: %w", kind, t.registry, t.challenge.Parameters["realm"], err)
	}
	t.token = tok.Token
	if t.token == "" {
		t.token = tok.AccessToken
	}
	t.renewAt = issued.Add(tokenLifetime(tok) / tokenRenewDivisor)
	return t.token, nil
}

func (t *tokenTransport) discard(token string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.token == token {
		t.token = ""
	}
}

func closeUnsent(req *http.Request, attempt int, err error) error {
	if attempt > 1 || req.Body == nil {
		return err
	}
	closeErr := req.Body.Close()
	return errors.Join(err, closeErr)
}

func withToken(req *http.Request, token string, attempt int) (*http.Request, error) {
	out := req.Clone(req.Context())
	if attempt > 1 && req.GetBody != nil {
		body, err := req.GetBody()
		if err != nil {
			return nil, fmt.Errorf("rewind request body: %w", err)
		}
		out.Body = body
	}
	out.Header.Set("Authorization", "Bearer "+token)
	return out, nil
}

func replayable(req *http.Request) bool {
	return req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
}

func tokenLifetime(tok *transport.Token) time.Duration {
	if tok.ExpiresIn <= 0 {
		return defaultTokenLifetime
	}
	return time.Duration(tok.ExpiresIn) * time.Second
}

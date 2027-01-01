package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	"github.com/team-loco/loco/cmd/internal/keychain"
	authv1 "github.com/team-loco/loco/gen/go/loco/auth/v1"
	"github.com/team-loco/loco/gen/go/loco/auth/v1/authv1connect"
)

type abortingRefresh struct {
	authv1connect.UnimplementedAuthServiceHandler
	store *memoryStore
	host  string
	delay time.Duration
	calls int
}

func (a *abortingRefresh) RefreshCLIToken(
	context.Context, *authv1.RefreshCLITokenRequest,
) (*authv1.RefreshCLITokenResponse, error) {
	a.calls++
	// This call loses the race to a concurrent process, which stores its tokens after delay.
	rotated := keychain.UserToken{
		Host: a.host, Token: "rotated", RefreshToken: "rotated-refresh",
		ExpiresAt: time.Now().Add(time.Hour),
	}
	time.AfterFunc(a.delay, func() {
		a.store.mu.Lock()
		defer a.store.mu.Unlock()
		a.store.token = &rotated
	})
	return nil, connect.NewError(connect.CodeAborted, "just rotated")
}

type memoryStore struct {
	mu    sync.Mutex
	token *keychain.UserToken
}

func (m *memoryStore) Get() (*keychain.UserToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.token, nil
}

func (m *memoryStore) Set(t keychain.UserToken) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.token = &t
	return nil
}

func (m *memoryStore) Delete() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.token = nil
	return nil
}

func TestFreshTokenUsesTheTokensOfAConcurrentRefresh(t *testing.T) {
	store := &memoryStore{}
	handler := &abortingRefresh{store: store, delay: 300 * time.Millisecond}
	server := connect.NewServer()
	authv1connect.RegisterAuthServiceHandler(server, handler)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	api := httptest.NewServer(mux)
	t.Cleanup(api.Close)
	handler.host = api.URL
	store.token = &keychain.UserToken{
		Host: api.URL, Token: startToken, RefreshToken: "old-refresh", ExpiresAt: time.Now().Add(-time.Minute),
	}

	got, err := FreshToken(t.Context(), api.URL, store)
	if err != nil || got.Token != "rotated" {
		t.Fatalf("FreshToken = %+v, %v; want the rotated token", got, err)
	}
	if handler.calls != 1 {
		t.Fatalf("refresh calls = %d, want 1", handler.calls)
	}
}

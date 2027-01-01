package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/team-loco/loco/cmd/internal/host"
	"github.com/team-loco/loco/internal/rpc"
	"github.com/team-loco/loco/internal/sleep"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/keychain"
	authv1 "github.com/team-loco/loco/gen/go/loco/auth/v1"
)

var (
	errSessionEnded = connect.NewError(
		connect.CodeUnauthenticated, "your session ended. Run `loco login` to sign in again",
	)
	ErrLoginRequired = errors.New("login required - please run 'loco login'")
)

const (
	refreshWindow = 5 * time.Minute
	// renewalWait is how long another process gets to store the tokens it renewed.
	renewalWait     = 5 * time.Second
	renewalInterval = 100 * time.Millisecond
)

// Login holds the clients for an authenticated command.
type Login struct {
	Clients  *rpc.Clients
	APIToken bool
}

// ResolveLogin resolves the host and the stored login, refreshing a token near expiry.
func ResolveLogin(cmd *cobra.Command) (Login, error) {
	apiHost, err := host.GetHost(cmd)
	if err != nil {
		return Login{}, err
	}
	store, err := keychain.ForCurrentUser()
	if err != nil {
		return Login{}, err
	}
	return StoredLogin(cmd.Context(), apiHost, store)
}

// StoredLogin is the login in store, refreshed when its token is near expiry.
func StoredLogin(ctx context.Context, apiHost string, store keychain.TokenStore) (Login, error) {
	locoToken, err := FreshToken(ctx, apiHost, store)
	if err != nil {
		return Login{}, err
	}
	login := &storedLogin{host: apiHost, store: store, token: locoToken}
	return Login{Clients: rpc.ForLogin(apiHost, login.accessToken)}, nil
}

// storedLogin is the login in the token store, for a command that can outlive its access token.
type storedLogin struct {
	host  string
	store keychain.TokenStore

	mu    sync.Mutex
	token *keychain.UserToken
}

// accessToken is an rpc.TokenSource. It reads the store again for an expiring or refused token, and finds
// there the token of another command that renewed the login.
func (l *storedLogin) accessToken(ctx context.Context, refused string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if expiresSoon(l.token) || l.token.Token == refused {
		token, err := FreshToken(ctx, l.host, l.store)
		if err != nil {
			return "", err
		}
		l.token = token
	}
	if l.token.Token == refused {
		return "", errSessionEnded
	}
	return l.token.Token, nil
}

func expiresSoon(token *keychain.UserToken) bool {
	return token.ExpiresAt.Before(time.Now().Add(refreshWindow))
}

func FreshToken(ctx context.Context, apiHost string, store keychain.TokenStore) (*keychain.UserToken, error) {
	locoToken, err := store.Get()
	if errors.Is(err, keychain.ErrNotFound) {
		return nil, ErrLoginRequired
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read token from keychain: %w", err)
	}
	if locoToken.Host == "" {
		return nil, ErrLoginRequired
	}
	if locoToken.Host != apiHost {
		return nil, fmt.Errorf(
			"logged in to %s, not %s - run 'loco login --host %s' to switch",
			locoToken.Host,
			apiHost,
			apiHost,
		)
	}

	if !expiresSoon(locoToken) {
		return locoToken, nil
	}

	slog.Debug("token is expired or will expire soon", "expires_at", locoToken.ExpiresAt)
	if locoToken.RefreshToken == "" {
		return nil, errSessionEnded
	}
	slog.Debug("attempting silent token refresh")
	refreshed, err := refreshLocoToken(ctx, apiHost, locoToken.RefreshToken, store)
	if connect.CodeOf(err) == connect.CodeAborted {
		if stored := awaitRenewal(ctx, store, locoToken); stored != nil {
			return stored, nil
		}
	}
	if connect.CodeOf(err) == connect.CodeUnauthenticated {
		return nil, errSessionEnded
	}
	if err != nil {
		return nil, fmt.Errorf("token expired and refresh failed. Please re-login via `loco login`: %w", err)
	}
	return refreshed, nil
}

// awaitRenewal returns the tokens of another process that is renewing old, or nil when it stores none in time.
// Sending old's refresh token again later would end the session.
func awaitRenewal(ctx context.Context, store keychain.TokenStore, old *keychain.UserToken) *keychain.UserToken {
	ctx, cancel := context.WithTimeout(ctx, renewalWait)
	defer cancel()
	for {
		stored, err := store.Get()
		if err == nil && stored.Host == old.Host && stored.RefreshToken != old.RefreshToken {
			return stored
		}
		if sleep.For(ctx, renewalInterval) != nil {
			return nil
		}
	}
}

// refreshLocoToken calls the RefreshCLIToken RPC using the stored refresh token,
// stores the new token pair in the keychain, and returns the updated UserToken.
func refreshLocoToken(
	ctx context.Context,
	apiHost, refreshToken string,
	store keychain.TokenStore,
) (*keychain.UserToken, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	httpClient := rpc.NewHTTPClient()
	authClients := rpc.NewHTTPClients(httpClient, apiHost, "")
	authClient := authClients.Auth
	req := &authv1.RefreshCLITokenRequest{
		RefreshToken: refreshToken,
	}
	resp, err := authClient.RefreshCLIToken(ctx, req)
	if err != nil {
		return nil, err
	}

	newToken := TokenFromCLITokens(apiHost, resp.GetTokens())
	if err = store.Set(*newToken); err != nil {
		return nil, err
	}
	slog.Debug("token refreshed and stored in keychain")
	return newToken, nil
}

func TokenFromCLITokens(apiHost string, tokens *authv1.CLITokens) *keychain.UserToken {
	lifetime := time.Duration(tokens.GetExpiresIn())*time.Second - 10*time.Minute
	return &keychain.UserToken{
		Host:         apiHost,
		Token:        tokens.GetAccessToken(),
		RefreshToken: tokens.GetRefreshToken(),
		ExpiresAt:    time.Now().Add(lifetime),
	}
}

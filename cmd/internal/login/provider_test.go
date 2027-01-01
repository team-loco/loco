package login

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"net/http/httptest"

	tea "charm.land/bubbletea/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/charmbracelet/x/ansi"

	"connectrpc.com/connect/v2"
	authv1 "github.com/team-loco/loco/gen/go/loco/auth/v1"
	"github.com/team-loco/loco/gen/go/loco/auth/v1/authv1connect"
)

type fakeCLIAuth struct {
	authv1connect.UnimplementedAuthServiceHandler

	mu        sync.Mutex
	challenge string
	polls     int
}

func (f *fakeCLIAuth) ExchangeCLICode(
	_ context.Context,
	req *authv1.ExchangeCLICodeRequest,
) (*authv1.ExchangeCLICodeResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sum := sha256.Sum256([]byte(req.GetCodeVerifier()))
	if req.GetCode() != "the-code" || base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge {
		return nil, connect.NewError(connect.CodeUnauthenticated, "bad code")
	}
	return &authv1.ExchangeCLICodeResponse{Tokens: &authv1.CLITokens{
		AccessToken: "loco_s_x", RefreshToken: "loco_r_x", ExpiresIn: 3600,
	}}, nil
}

func (f *fakeCLIAuth) PollDeviceLogin(
	_ context.Context,
	_ *authv1.PollDeviceLoginRequest,
) (*authv1.PollDeviceLoginResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.polls++
	switch f.polls {
	case 1:
		return &authv1.PollDeviceLoginResponse{}, nil
	case 2:
		return nil, connect.NewError(connect.CodeResourceExhausted, "slow down")
	case 3, 4:
		return nil, connect.NewError(connect.CodeUnavailable, "sign-in is temporarily unavailable")
	default:
		return &authv1.PollDeviceLoginResponse{Tokens: &authv1.CLITokens{AccessToken: "loco_s_d"}}, nil
	}
}

func newFakeCLIAuth(t *testing.T) (*fakeCLIAuth, authv1connect.AuthServiceClient) {
	t.Helper()
	fake := &fakeCLIAuth{}
	server := connect.NewServer()
	authv1connect.RegisterAuthServiceHandler(server, fake)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	transport := connecthttp.NewTransport(srv.Client(), srv.URL)
	return fake, authv1connect.NewAuthServiceClient(connect.NewClient(transport))
}

func fakeBrowser(t *testing.T, fake *fakeCLIAuth, mutate func(url.Values)) func(context.Context, string) error {
	t.Helper()
	return func(_ context.Context, raw string) error {
		u, err := url.Parse(raw)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(raw, "https://app.loco.test/cli/login?") {
			return fmt.Errorf("unexpected login url %s", raw)
		}
		q := u.Query()
		fake.mu.Lock()
		fake.challenge = q.Get("challenge")
		fake.mu.Unlock()
		callback := url.Values{"code": {"the-code"}, "state": {q.Get("state")}}
		mutate(callback)
		// The loopback server is serving before the browser opens, so the callback completes here.
		req, err := http.NewRequestWithContext(
			t.Context(), http.MethodGet,
			"http://127.0.0.1:"+q.Get("port")+"/callback?"+callback.Encode(), http.NoBody,
		)
		if err != nil {
			t.Errorf("callback request: %v", err)
			return err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Errorf("callback: %v", err)
			return err
		}
		if err = resp.Body.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
		return nil
	}
}

func TestBrowserLoginExchangesCode(t *testing.T) {
	fake, client := newFakeCLIAuth(t)
	tokens, err := browserLogin(t.Context(), client, "https://app.loco.test", fakeBrowser(t, fake, func(url.Values) {}))
	if err != nil {
		t.Fatalf("browser login: %v", err)
	}
	if tokens.GetAccessToken() != "loco_s_x" || tokens.GetRefreshToken() != "loco_r_x" {
		t.Fatalf("tokens = %+v", tokens)
	}
}

func TestBrowserLoginRejectsWrongStateAndCancellation(t *testing.T) {
	fake, client := newFakeCLIAuth(t)

	expiring := expiringContext{Context: t.Context(), done: make(chan struct{})}
	forged := fakeBrowser(t, fake, func(q url.Values) {
		q.Set("state", "forged")
	})
	_, err := browserLogin(expiring, client, "https://app.loco.test", func(ctx context.Context, raw string) error {
		// The login times out only after the forged callback was answered.
		defer close(expiring.done)
		return forged(ctx, raw)
	})
	if !errors.Is(err, errLoginTimedOut) {
		t.Fatalf("forged state: %v", err)
	}

	_, err = browserLogin(t.Context(), client, "https://app.loco.test", fakeBrowser(t, fake, func(q url.Values) {
		q.Del("code")
		q.Set("error", "access_denied")
	}))
	if err == nil || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("canceled login: %v", err)
	}
}

func TestPollDeviceLoginKeepsPolling(t *testing.T) {
	fake, client := newFakeCLIAuth(t)
	var reports []bool
	tokens, err := pollDeviceLogin(
		t.Context(),
		client,
		"device",
		time.Millisecond,
		time.Millisecond,
		func(failing bool) {
			reports = append(reports, failing)
		},
	)
	if err != nil {
		t.Fatalf("poll: %v", err)
	}
	if tokens.GetAccessToken() != "loco_s_d" || fake.polls != 5 || !slices.Equal(reports, []bool{true, false}) {
		t.Fatalf("tokens = %+v after %d polls with reports %v", tokens, fake.polls, reports)
	}
}

// expiringContext reports a passed deadline once done closes.
type expiringContext struct {
	context.Context
	done chan struct{}
}

func (c expiringContext) Done() <-chan struct{} { return c.done }

func (c expiringContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func TestUserAgentNamesTheCLIVersionSystemAndHost(t *testing.T) {
	t.Parallel()
	got := userAgent(Options{Command: "loco login", Version: "v1.2.3"})
	if !regexp.MustCompile(`^loco/v1\.2\.3 \([a-z0-9]+ [a-z0-9]+; [^();]+\)$`).MatchString(got) {
		t.Fatalf("user agent = %q", got)
	}
}

var deviceLoginStarted = &authv1.StartDeviceLoginResponse{
	UserCode:                "ABCD-EFGH",
	VerificationUri:         "https://loco.test/device",
	VerificationUriComplete: "https://loco.test/device?code=ABCD-EFGH",
	ExpiresIn:               600,
}

func TestDeviceLoginCopiesUserCode(t *testing.T) {
	m := initialModel(deviceLoginStarted, time.Now(), func() tea.Msg { return authSuccessMsg{} })
	msgs, ok := m.Init()().(tea.BatchMsg)
	if !ok {
		t.Fatal("device login did not initialize a batch of commands")
	}
	for _, cmd := range msgs {
		if reflect.DeepEqual(cmd(), tea.SetClipboard(deviceLoginStarted.GetUserCode())()) {
			return
		}
	}
	t.Fatal("device login did not request copying the user code")
}

func TestDeviceLoginShowsCodeLinksAndTimeLeft(t *testing.T) {
	expiresAt := time.Now().Add(5*time.Minute + 30*time.Second)
	view := ansi.Strip(initialModel(deviceLoginStarted, expiresAt, nil).View().Content)
	for _, text := range []string{
		deviceLoginStarted.GetUserCode(),
		deviceLoginStarted.GetVerificationUri(),
		deviceLoginStarted.GetVerificationUriComplete(),
		"Code already copied to clipboard.",
		"Code expires in 6 minutes.",
	} {
		if !strings.Contains(view, text) {
			t.Fatalf("device login view does not contain %q: %s", text, view)
		}
	}
}

func TestDeviceLoginShowsThatItIsRetrying(t *testing.T) {
	var m tea.Model = initialModel(deviceLoginStarted, time.Now(), nil)
	for _, failing := range []bool{true, false} {
		m, _ = m.Update(retryingMsg(failing))
		if view := ansi.Strip(m.View().Content); strings.Contains(view, retryingLine) != failing {
			t.Fatalf("view with failing polls %t: %s", failing, view)
		}
	}
}

func TestExpiryLine(t *testing.T) {
	t.Parallel()
	for in, want := range map[time.Duration]string{
		10 * time.Minute:       "Code expires in 10 minutes.",
		9*time.Minute + 59e9:   "Code expires in 10 minutes.",
		61 * time.Second:       "Code expires in 2 minutes.",
		60 * time.Second:       "Code expires in 1 minute.",
		59*time.Second + 500e6: "Code expires in 1 minute.",
		45 * time.Second:       "Code expires in 45 seconds.",
		400 * time.Millisecond: "Code expires in 1 second.",
		-time.Second:           "Code expires in 0 seconds.",
	} {
		if got := expiryLine(in); got != want {
			t.Errorf("expiryLine(%s) = %q, want %q", in, got, want)
		}
	}
}

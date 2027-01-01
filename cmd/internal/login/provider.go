package login

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"connectrpc.com/connect/v2"
	authv1 "github.com/team-loco/loco/gen/go/loco/auth/v1"
	"github.com/team-loco/loco/gen/go/loco/auth/v1/authv1connect"
	"github.com/team-loco/loco/internal/bearer"
)

const (
	loopbackTimeout = 5 * time.Minute
	deviceSlowDown  = 5 * time.Second

	retryingLine = "Loco can't finish the sign-in yet. Still trying."
)

var (
	errLoginTimedOut             = errors.New("timed out waiting for the browser")
	errLoginCanceled             = errors.New("login canceled")
	errBrowserLoginNeedsTerminal = errors.New("browser sign-in needs a terminal")
	errDeviceLoginExpired        = errors.New("the device code expired before sign-in was approved")

	errNoIdentityProvider = errors.New("this Loco server has no identity provider configured")
	errNoOrganization     = errors.New("the server returned no organization for this account")
	errUnexpectedListener = errors.New("unexpected listener address")
	errUnexpectedModel    = errors.New("unexpected model type")
)

type loopbackResult struct {
	code string
	err  error
}

const loopbackPage = `<!doctype html><meta charset="utf-8"><title>Loco</title>` +
	`<body style="font-family:system-ui,sans-serif;padding:48px;text-align:center">` +
	`<h1 style="font-size:20px">%s</h1><p>%s</p></body>`

func writeLoopbackPage(w http.ResponseWriter, status int, title, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if _, err := fmt.Fprintf(w, loopbackPage, html.EscapeString(title), html.EscapeString(message)); err != nil {
		slog.Debug("write loopback page", "error", err)
	}
}

func browserLogin(
	ctx context.Context,
	authClient authv1connect.AuthServiceClient,
	webHost string,
	open func(context.Context, string) error,
) (*authv1.CLITokens, error) {
	state := bearer.New("")
	verifier := bearer.New("")
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for the browser: %w", err)
	}
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		return nil, errUnexpectedListener
	}

	results := make(chan loopbackResult, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("state") != state {
			writeLoopbackPage(
				w,
				http.StatusBadRequest,
				"Sign-in failed",
				"This link does not match the running sign-in.",
			)
			return
		}
		if msg := q.Get("error"); msg != "" {
			writeLoopbackPage(w, http.StatusOK, "Sign-in canceled", "You can close this tab.")
			select {
			case results <- loopbackResult{err: fmt.Errorf("sign-in was canceled: %s", msg)}:
			default:
			}
			return
		}
		writeLoopbackPage(w, http.StatusOK, "You're signed in", "Return to your terminal. You can close this tab.")
		select {
		case results <- loopbackResult{code: q.Get("code")}:
		default:
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			slog.Debug("loopback server stopped", "error", serveErr)
		}
	}()
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if shutdownErr := srv.Shutdown(shutdownCtx); shutdownErr != nil {
			slog.Debug("loopback server shutdown", "error", shutdownErr)
		}
	}()

	q := url.Values{}
	q.Set("port", strconv.Itoa(addr.Port))
	q.Set("state", state)
	q.Set("challenge", challenge)
	loginURL := webHost + "/cli/login?" + q.Encode()
	fmt.Printf("Opening your browser to sign in. If it doesn't open, visit:\n\n  %s\n\n", loginURL)
	if openErr := open(ctx, loginURL); openErr != nil {
		slog.Debug("could not open browser", "error", openErr)
	}

	waitCtx, cancel := context.WithTimeout(ctx, loopbackTimeout)
	defer cancel()
	var result loopbackResult
	select {
	case <-waitCtx.Done():
		if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
			return nil, errLoginTimedOut
		}
		return nil, waitCtx.Err()
	case result = <-results:
	}
	if result.err != nil {
		return nil, result.err
	}

	resp, err := authClient.ExchangeCLICode(ctx, &authv1.ExchangeCLICodeRequest{
		Code:         result.code,
		CodeVerifier: verifier,
	})
	if err != nil {
		return nil, err
	}
	return resp.GetTokens(), nil
}

// pollDeviceLogin polls until the sign-in is approved. It calls retrying when polls start and stop
// failing because Loco is unavailable.
func pollDeviceLogin(
	ctx context.Context,
	authClient authv1connect.AuthServiceClient,
	deviceCode string,
	interval time.Duration,
	slowDown time.Duration,
	retrying func(bool),
) (*authv1.CLITokens, error) {
	failing := false
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(interval):
		}
		resp, err := authClient.PollDeviceLogin(ctx, &authv1.PollDeviceLoginRequest{
			DeviceCode: deviceCode,
		})
		if connect.CodeOf(err) == connect.CodeResourceExhausted {
			interval += slowDown
			continue
		}
		// The approval outlives a failed poll, so the next one can still collect the session.
		unavailable := connect.CodeOf(err) == connect.CodeUnavailable
		if unavailable != failing {
			failing = unavailable
			retrying(failing)
		}
		if unavailable {
			continue
		}
		if err != nil {
			return nil, err
		}
		if tokens := resp.GetTokens(); tokens != nil {
			return tokens, nil
		}
	}
}

func pollDeviceTokens(
	ctx, pollCtx context.Context,
	authClient authv1connect.AuthServiceClient,
	started *authv1.StartDeviceLoginResponse,
	retrying func(bool),
) (*authv1.CLITokens, error) {
	interval := time.Duration(started.GetInterval()) * time.Second
	tokens, err := pollDeviceLogin(pollCtx, authClient, started.GetDeviceCode(), interval, deviceSlowDown, retrying)
	if err != nil && ctx.Err() == nil && errors.Is(pollCtx.Err(), context.DeadlineExceeded) {
		return nil, errDeviceLoginExpired
	}
	return tokens, err
}

func deviceLogin(
	ctx context.Context,
	authClient authv1connect.AuthServiceClient,
	interactive bool,
) (*authv1.CLITokens, error) {
	started, err := authClient.StartDeviceLogin(ctx, &authv1.StartDeviceLoginRequest{})
	if err != nil {
		return nil, err
	}
	expiresIn := time.Duration(started.GetExpiresIn()) * time.Second
	expiresAt := time.Now().Add(expiresIn)
	pollCtx, cancelPoll := context.WithDeadline(ctx, expiresAt)
	defer cancelPoll()

	if !interactive {
		fmt.Printf("Open %s to approve this sign-in,\n", started.GetVerificationUriComplete())
		fmt.Printf("or open %s and enter the code %s\n", started.GetVerificationUri(), started.GetUserCode())
		fmt.Println(expiryLine(expiresIn))
		fmt.Println("Waiting for approval...")
		notice := sync.OnceFunc(func() { fmt.Fprintln(os.Stderr, retryingLine) })
		return pollDeviceTokens(ctx, pollCtx, authClient, started, func(failing bool) {
			if failing {
				notice()
			}
		})
	}

	var program *tea.Program
	poll := func() tea.Msg {
		tokens, pollErr := pollDeviceTokens(ctx, pollCtx, authClient, started, func(failing bool) {
			program.Send(retryingMsg(failing))
		})
		if pollErr != nil {
			return authErrorMsg{Error: pollErr}
		}
		return authSuccessMsg{Tokens: tokens}
	}

	program = tea.NewProgram(initialModel(started, expiresAt, poll))
	fm, err := program.Run()
	if err != nil {
		return nil, err
	}
	finalM, ok := fm.(model)
	if !ok {
		return nil, errUnexpectedModel
	}
	if finalM.err != nil {
		return nil, finalM.err
	}
	if finalM.tokens == nil {
		return nil, errLoginCanceled
	}
	return finalM.tokens, nil
}

// Package githubapp registers Loco's GitHub App from a manifest, the way GitHub's App Manifest flow
// describes, and writes its credentials as an API environment file.
package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/internal/host"
	"github.com/team-loco/loco/cmd/internal/login"
	"github.com/team-loco/loco/internal/bearer"
)

const (
	// The API's defaults for LOCO_GITHUB_URL and LOCO_GITHUB_API_URL; api/github_config.go owns them.
	defaultGitHubURL    = "https://github.com"
	defaultGitHubAPIURL = "https://api.github.com"

	// How long the operator has to finish creating the app on GitHub.
	callbackTimeout  = 30 * time.Minute
	apiVersion       = "2022-11-28"
	maxErrorBodySize = 64 << 10
	accessRead       = "read"
	accessWrite      = "write"
	shutdownTimeout  = 5 * time.Second
	convertTimeout   = 30 * time.Second
	// GitHub's longest app name.
	maxNameLength = 34
)

// The permissions api/pkg/githubapp uses: metadata lists repositories, contents reads branches,
// commits, files and archives and carries push events, members reads the role of the user who
// connects an organization's installation, and pull_requests reads pull requests, carries their
// events and writes the comment that says where a pull request's preview runs.
var permissions = map[string]string{
	"contents": accessRead, "metadata": accessRead, "members": accessRead, "pull_requests": accessWrite,
}

var (
	errTimedOut = errors.New("timed out waiting for GitHub to create the app")
	errName     = fmt.Errorf("set --name to the app's name, at most %d characters", maxNameLength)
)

type options struct {
	API, Web, Org, Name, Output, GitHubURL, GitHubAPIURL string
	Public                                               bool
}

// BuildGitHubAppCmd is the github-app command group.
func BuildGitHubAppCmd() *cobra.Command {
	group := &cobra.Command{Use: "github-app", Short: "Register the GitHub App Loco deploys from"}
	group.AddCommand(createCommand(login.OpenBrowser))
	return group
}

func createCommand(open func(context.Context, string) error) *cobra.Command {
	var opts options
	command := &cobra.Command{
		Use:   "create",
		Short: "Create the GitHub App on GitHub and write its credentials as an API environment file",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return create(cmd.Context(), opts, cmd.OutOrStdout(), open)
		},
	}
	flags := command.Flags()
	flags.StringVar(&opts.API, "api", "", "Public API URL")
	flags.StringVar(&opts.Web, "web", "", "Public dashboard URL")
	flags.StringVar(&opts.Name, "name", "", "App name, unique on GitHub")
	flags.StringVar(&opts.Output, "output", "", "New environment file for the app's credentials")
	flags.StringVar(&opts.Org, "org", "", "Organization on GitHub that owns the app; your personal account when empty")
	flags.BoolVar(&opts.Public, "public", false, "Let other GitHub accounts install the app")
	flags.StringVar(
		&opts.GitHubURL, "github-url", defaultGitHubURL, "Base URL of GitHub's web pages, as LOCO_GITHUB_URL",
	)
	flags.StringVar(
		&opts.GitHubAPIURL, "github-api-url", defaultGitHubAPIURL,
		"Base URL of GitHub's REST API, as LOCO_GITHUB_API_URL",
	)
	for _, name := range []string{"api", "web", "name", "output"} {
		if err := command.MarkFlagRequired(name); err != nil {
			panic(err)
		}
	}
	return command
}

func create(ctx context.Context, opts options, out io.Writer, open func(context.Context, string) error) (err error) {
	for _, flag := range []struct {
		name  string
		value *string
	}{
		{"--api", &opts.API}, {"--web", &opts.Web},
		{"--github-url", &opts.GitHubURL}, {"--github-api-url", &opts.GitHubAPIURL},
	} {
		if _, err = host.ParseURL(flag.name, *flag.value); err != nil {
			return err
		}
		*flag.value = strings.TrimRight(*flag.value, "/")
	}
	if opts.Name == "" || len([]rune(opts.Name)) > maxNameLength {
		return errName
	}
	// Created first, so a path in use fails before GitHub has an app whose credentials have nowhere to go.
	file, err := os.OpenFile(opts.Output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	saved := false
	defer func() {
		if saved {
			return
		}
		if closeErr := file.Close(); !errors.Is(closeErr, os.ErrClosed) {
			err = errors.Join(err, closeErr)
		}
		err = errors.Join(err, os.Remove(opts.Output))
	}()

	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen for the browser: %w", err)
	}
	local := "http://" + listener.Addr().String()
	state := bearer.New("")
	page, err := formPage(opts, local+"/callback", state)
	if err != nil {
		return err
	}
	codes := make(chan string, 1)
	srv := &http.Server{Handler: handler(page, state, codes), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if serveErr := srv.Serve(listener); !errors.Is(serveErr, http.ErrServerClosed) {
			slog.Debug("manifest server stopped", "error", serveErr)
		}
	}()
	defer func() {
		shutdownCtx, cancelShutdown := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		defer cancelShutdown()
		if shutdownErr := srv.Shutdown(shutdownCtx); shutdownErr != nil {
			slog.Debug("manifest server shutdown", "error", shutdownErr)
		}
	}()

	const opening = "Opening your browser to create the app on GitHub. If it doesn't open, visit:\n\n  %s\n\n"
	if _, err = fmt.Fprintf(out, opening, local); err != nil {
		return err
	}
	if openErr := open(ctx, local); openErr != nil {
		slog.Debug("could not open browser", "error", openErr)
	}
	waitCtx, cancel := context.WithTimeout(ctx, callbackTimeout)
	defer cancel()
	var code string
	select {
	case <-waitCtx.Done():
		if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
			return errTimedOut
		}
		return waitCtx.Err()
	case code = <-codes:
	}

	app, err := convert(ctx, opts.GitHubAPIURL, code)
	if err != nil {
		return err
	}
	_, err = io.WriteString(file, app.envFile(opts))
	if err = errors.Join(err, file.Close()); err != nil {
		const unsaved = "save the credentials of %s: %w; GitHub returns them once, so delete the app there and rerun"
		return fmt.Errorf(unsaved, app.HTMLURL, err)
	}
	saved = true
	_, err = fmt.Fprintf(
		out, summary, app.HTMLURL, opts.GitHubURL, app.Slug, opts.Output, app.ID, app.Slug, app.ClientID,
	)
	return err
}

const summary = `Created %s
Install it: %s/apps/%s/installations/new

Wrote its credentials to %s. Add its lines to the API environment file, or set these
control-plane chart values with a Secret holding private-key, client-secret and webhook-secret:

api:
  github:
    appId: %d
    appSlug: %s
    clientId: %s
    existingSecret:
      name: SECRET_NAME
      webhookSecretKey: webhook-secret
`

// manifest is the app GitHub creates, in the format of GitHub's App Manifest flow.
type manifest struct {
	Name           string `json:"name"`
	URL            string `json:"url"`
	HookAttributes struct {
		URL    string `json:"url"`
		Active bool   `json:"active"`
	} `json:"hook_attributes"`
	RedirectURL  string   `json:"redirect_url"`
	CallbackURLs []string `json:"callback_urls"`
	SetupURL     string   `json:"setup_url"`
	Public       bool     `json:"public"`
	// The dashboard's setup page asks the user to authorize the app; GitHub skips the setup URL
	// when it asks itself.
	RequestOAuthOnInstall bool              `json:"request_oauth_on_install"`
	DefaultEvents         []string          `json:"default_events"`
	DefaultPermissions    map[string]string `json:"default_permissions"`
}

func newManifest(opts options, redirect string) manifest {
	setup := opts.Web + "/github/setup"
	m := manifest{
		Name:               opts.Name,
		URL:                opts.Web,
		RedirectURL:        redirect,
		CallbackURLs:       []string{setup},
		SetupURL:           setup,
		Public:             opts.Public,
		DefaultEvents:      []string{"push", "pull_request"},
		DefaultPermissions: permissions,
	}
	m.HookAttributes.URL = opts.API + "/github/webhook"
	m.HookAttributes.Active = true
	return m
}

var formTemplate = template.Must(template.New("form").Parse(`<!doctype html><meta charset="utf-8">
<title>Create the Loco GitHub App</title>
<body style="font-family:system-ui,sans-serif;padding:48px;text-align:center">
<form id="manifest" method="post" action="{{.Action}}">
<input type="hidden" name="manifest" value="{{.Manifest}}">
<button type="submit">Continue to GitHub</button>
</form>
<script>document.getElementById("manifest").submit()</script>
</body>`))

// formPage posts the manifest to GitHub's new-app page of the organization, or of the user without one.
func formPage(opts options, redirect, state string) (string, error) {
	encoded, err := json.Marshal(newManifest(opts, redirect))
	if err != nil {
		return "", fmt.Errorf("encode the manifest: %w", err)
	}
	action := opts.GitHubURL + "/settings/apps/new"
	if opts.Org != "" {
		action = opts.GitHubURL + "/organizations/" + url.PathEscape(opts.Org) + "/settings/apps/new"
	}
	var page strings.Builder
	err = formTemplate.Execute(&page, struct{ Action, Manifest string }{
		action + "?" + url.Values{"state": {state}}.Encode(), string(encoded),
	})
	if err != nil {
		return "", fmt.Errorf("render the manifest page: %w", err)
	}
	return page.String(), nil
}

func handler(page, state string, codes chan<- string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if _, err := io.WriteString(w, page); err != nil {
			slog.Debug("write manifest page", "error", err)
		}
	})
	mux.HandleFunc("GET /callback", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if query.Get("state") != state {
			http.Error(w, "This link does not match the running locoadm github-app create.", http.StatusBadRequest)
			return
		}
		const done = "GitHub created the app. Return to your terminal; you can close this tab.\n"
		if _, err := io.WriteString(w, done); err != nil {
			slog.Debug("write callback page", "error", err)
		}
		select {
		case codes <- query.Get("code"):
		default:
		}
	})
	return mux
}

// app is GitHub's answer to the manifest conversion.
type app struct {
	ID            int64  `json:"id"`
	Slug          string `json:"slug"`
	HTMLURL       string `json:"html_url"`
	ClientID      string `json:"client_id"`
	ClientSecret  string `json:"client_secret"`
	PEM           string `json:"pem"`
	WebhookSecret string `json:"webhook_secret"`
}

// convert trades the code GitHub sent to the redirect URL for the app's credentials.
func convert(ctx context.Context, apiURL, code string) (app, error) {
	endpoint := apiURL + "/app-manifests/" + url.PathEscape(code) + "/conversions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return app{}, fmt.Errorf("build the manifest conversion: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-Github-Api-Version", apiVersion)
	resp, err := (&http.Client{Timeout: convertTimeout}).Do(req)
	if err != nil {
		return app{}, fmt.Errorf("convert the manifest code: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodySize))
		if readErr != nil {
			return app{}, fmt.Errorf("read GitHub's %d answer: %w", resp.StatusCode, readErr)
		}
		return app{}, fmt.Errorf("convert the manifest code: GitHub answered %d: %s", resp.StatusCode, body)
	}
	var created app
	if err = json.NewDecoder(resp.Body).Decode(&created); err != nil {
		return app{}, fmt.Errorf("decode the manifest conversion: %w", err)
	}
	return created, nil
}

// envFile writes the app's settings in the .env format locoadm init --api-env-file reads, with the
// GitHub hosts when they are not the API's defaults.
func (a app) envFile(opts options) string {
	quote := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	entries := [][2]string{
		{"LOCO_GITHUB_APP_ID", strconv.FormatInt(a.ID, 10)},
		{"LOCO_GITHUB_APP_SLUG", a.Slug},
		{"LOCO_GITHUB_APP_PRIVATE_KEY", a.PEM},
		{"LOCO_GITHUB_CLIENT_ID", a.ClientID},
		{"LOCO_GITHUB_CLIENT_SECRET", a.ClientSecret},
		{"LOCO_GITHUB_WEBHOOK_SECRET", a.WebhookSecret},
	}
	if opts.GitHubURL != defaultGitHubURL {
		entries = append(entries, [2]string{"LOCO_GITHUB_URL", opts.GitHubURL})
	}
	if opts.GitHubAPIURL != defaultGitHubAPIURL {
		entries = append(entries, [2]string{"LOCO_GITHUB_API_URL", opts.GitHubAPIURL})
	}
	var out strings.Builder
	for _, entry := range entries {
		fmt.Fprintf(&out, "%s=\"%s\"\n", entry[0], quote.Replace(entry[1]))
	}
	return out.String()
}

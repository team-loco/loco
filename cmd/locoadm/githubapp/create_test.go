package githubapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"sigs.k8s.io/yaml"
)

const (
	syntheticCode          = "synthetic-code"
	enterpriseURL          = "https://github.example"
	syntheticClientSecret  = "synthetic-client-secret"
	syntheticWebhookSecret = "synthetic-webhook-secret"
	//nolint:gosec // Synthetic text in PEM armour, not a key.
	syntheticPEM = "-----BEGIN RSA PRIVATE KEY-----\nc3ludGhldGlj\n-----END RSA PRIVATE KEY-----\n"
)

var (
	formAction   = regexp.MustCompile(`action="([^"]*)"`)
	formManifest = regexp.MustCompile(`name="manifest" value="([^"]*)"`)
	syntheticApp = app{
		ID: 4242, Slug: "loco-test", HTMLURL: "https://github.example/apps/loco-test", ClientID: "Iv1.synthetic",
		ClientSecret: syntheticClientSecret, PEM: syntheticPEM, WebhookSecret: syntheticWebhookSecret,
	}
)

// fakeGitHub answers the manifest conversion for syntheticCode and counts the conversions.
func fakeGitHub(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	conversions := new(atomic.Int32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/app-manifests/"+syntheticCode+"/conversions" {
			http.NotFound(w, r)
			return
		}
		conversions.Add(1)
		w.WriteHeader(http.StatusCreated)
		if err := json.NewEncoder(w).Encode(syntheticApp); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	return server, conversions
}

// browser plays the operator: it loads the manifest page, then follows GitHub's redirect with code.
type browser struct {
	t        *testing.T
	code     string
	action   string
	manifest manifest
}

func (b *browser) open(ctx context.Context, local string) error {
	page := b.get(ctx, local, http.StatusOK)
	b.action = html.UnescapeString(formAction.FindStringSubmatch(page)[1])
	encoded := html.UnescapeString(formManifest.FindStringSubmatch(page)[1])
	if err := json.Unmarshal([]byte(encoded), &b.manifest); err != nil {
		b.t.Fatal(err)
	}
	action, err := url.Parse(b.action)
	if err != nil {
		b.t.Fatal(err)
	}
	callback := b.manifest.RedirectURL + "?" + url.Values{"code": {b.code}, "state": {"forged"}}.Encode()
	b.get(ctx, callback, http.StatusBadRequest)
	b.get(ctx, b.manifest.RedirectURL+"?"+url.Values{
		"code": {b.code}, "state": {action.Query().Get("state")},
	}.Encode(), http.StatusOK)
	return nil
}

func (b *browser) get(ctx context.Context, target string, want int) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		b.t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	if resp.StatusCode != want {
		b.t.Fatalf("GET %s answered %d, want %d", target, resp.StatusCode, want)
	}
	return string(body)
}

func run(t *testing.T, open func(context.Context, string) error, args ...string) (string, error) {
	t.Helper()
	cmd := createCommand(open)
	output := new(bytes.Buffer)
	cmd.SetOut(output)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return output.String(), err
}

func TestCreateRegistersTheAppAndWritesItsCredentials(t *testing.T) {
	for _, tt := range []struct {
		name       string
		org        []string
		actionPath string
	}{
		{name: "organization", org: []string{"--org", "acme"}, actionPath: "/organizations/acme/settings/apps/new"},
		{name: "personal account", actionPath: "/settings/apps/new"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			github, conversions := fakeGitHub(t)
			output := filepath.Join(t.TempDir(), "github.yaml")
			b := &browser{t: t, code: syntheticCode}
			args := append([]string{
				"--api", "https://api.example.com/", "--web", "https://app.example.com",
				"--name", "Loco Example", "--public", "--output", output,
				"--github-url", enterpriseURL, "--github-api-url", github.URL,
			}, tt.org...)
			stdout, err := run(t, b.open, args...)
			if err != nil {
				t.Fatal(err)
			}

			action, err := url.Parse(b.action)
			if err != nil {
				t.Fatal(err)
			}
			if action.Scheme+"://"+action.Host != enterpriseURL || action.Path != tt.actionPath {
				t.Errorf("form posts to %s, want https://github.example%s", b.action, tt.actionPath)
			}
			want := manifest{
				Name:          "Loco Example",
				URL:           "https://app.example.com",
				RedirectURL:   b.manifest.RedirectURL,
				CallbackURLs:  []string{"https://app.example.com/github/setup"},
				SetupURL:      "https://app.example.com/github/setup",
				Public:        true,
				DefaultEvents: []string{"push", "pull_request"},
				DefaultPermissions: map[string]string{
					"contents": accessRead, "metadata": accessRead, "members": accessRead, "pull_requests": accessWrite,
				},
			}
			want.HookAttributes.URL = "https://api.example.com/github/webhook"
			want.HookAttributes.Active = true
			if !reflect.DeepEqual(b.manifest, want) {
				t.Errorf("manifest = %+v, want %+v", b.manifest, want)
			}
			if got := conversions.Load(); got != 1 {
				t.Errorf("converted the code %d times, want once", got)
			}

			info, err := os.Stat(output)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0600 {
				t.Errorf("credentials file mode = %v, want 0600", info.Mode().Perm())
			}
			lines, err := os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			var secret struct {
				StringData map[string]string `json:"stringData"`
			}
			if err = yaml.UnmarshalStrict(append([]byte("stringData:\n"), lines...), &secret); err != nil {
				t.Fatal(err)
			}
			env := secret.StringData
			wantEnv := map[string]string{
				"LOCO_GITHUB_APP_ID":          "4242",
				"LOCO_GITHUB_APP_SLUG":        "loco-test",
				"LOCO_GITHUB_APP_PRIVATE_KEY": syntheticPEM,
				"LOCO_GITHUB_CLIENT_ID":       "Iv1.synthetic",
				"LOCO_GITHUB_CLIENT_SECRET":   syntheticClientSecret,
				"LOCO_GITHUB_WEBHOOK_SECRET":  syntheticWebhookSecret,
				"LOCO_GITHUB_URL":             enterpriseURL,
				"LOCO_GITHUB_API_URL":         github.URL,
			}
			if !maps.Equal(env, wantEnv) {
				t.Errorf("credentials file = %v, want %v", env, wantEnv)
			}

			for _, secret := range []string{syntheticClientSecret, syntheticWebhookSecret, "c3ludGhldGlj"} {
				if strings.Contains(stdout, secret) {
					t.Errorf("stdout shows a secret: %s", stdout)
				}
			}
			for _, value := range []string{"appId: 4242", "appSlug: loco-test", "clientId: Iv1.synthetic",
				"https://github.example/apps/loco-test/installations/new"} {
				if !strings.Contains(stdout, value) {
					t.Errorf("stdout lacks %q:\n%s", value, stdout)
				}
			}
		})
	}
}

func TestCreateRefusesAnExistingOutputBeforeGitHub(t *testing.T) {
	output := filepath.Join(t.TempDir(), "github.yaml")
	if err := os.WriteFile(output, []byte("KEEP=1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	opened := false
	_, err := run(t, func(context.Context, string) error {
		opened = true
		return nil
	}, "--api", "https://api.example.com", "--web", "https://app.example.com", "--name", "Loco", "--output", output)
	if !errors.Is(err, fs.ErrExist) {
		t.Fatalf("err = %v, want fs.ErrExist", err)
	}
	if opened {
		t.Error("opened the browser for an output path in use")
	}
	data, err := os.ReadFile(output)
	if err != nil || string(data) != "KEEP=1\n" {
		t.Errorf("existing file changed: %q, %v", data, err)
	}
}

func TestCreateLeavesNoFileWhenTheConversionFails(t *testing.T) {
	github, _ := fakeGitHub(t)
	output := filepath.Join(t.TempDir(), "github.yaml")
	b := &browser{t: t, code: "unknown-code"}
	_, err := run(t, b.open, "--api", "https://api.example.com", "--web", "https://app.example.com",
		"--name", "Loco", "--output", output, "--github-api-url", github.URL)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v, want GitHub's 404", err)
	}
	if _, statErr := os.Stat(output); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("credentials file left behind: %v", statErr)
	}
}

func TestCreateRejectsANameGitHubRefusesBeforeTheOutputFile(t *testing.T) {
	for _, name := range []string{"", strings.Repeat("n", maxNameLength+1)} {
		output := filepath.Join(t.TempDir(), "github.yaml")
		opened := false
		_, err := run(t, func(context.Context, string) error {
			opened = true
			return nil
		}, "--api", "https://api.example.com", "--web", "https://app.example.com", "--name", name, "--output", output)
		if !errors.Is(err, errName) {
			t.Errorf("--name %q: err = %v, want errName", name, err)
		}
		if opened {
			t.Errorf("--name %q opened the browser", name)
		}
		if _, statErr := os.Stat(output); !errors.Is(statErr, fs.ErrNotExist) {
			t.Errorf("--name %q created the credentials file: %v", name, statErr)
		}
	}
}

package githubapp_test

import (
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"

	"github.com/team-loco/loco/api/pkg/githubapp"
	"github.com/team-loco/loco/internal/githubtest"
)

const (
	installationID = 7
	mainBranch     = "main"
	acmeWeb        = "acme/web"
)

func newApp(t *testing.T) (*githubtest.Server, *githubapp.App) {
	t.Helper()
	server := githubtest.New(t)
	return server, githubapp.New(fakeConfig(server), http.DefaultClient)
}

func gitHubStatus(t *testing.T, err error) (int, string) {
	t.Helper()
	gitHubErr, ok := errors.AsType[*githubapp.Error](err)
	if !ok {
		t.Fatalf("err = %v, want a GitHub error", err)
	}
	return gitHubErr.Status, gitHubErr.Message
}

func TestInstallURLCarriesTheState(t *testing.T) {
	t.Parallel()
	server, app := newApp(t)
	raw := app.InstallURL("state&value")
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if want := server.URL + "/apps/" + githubtest.AppSlug + "/installations/new"; raw[:len(want)] != want {
		t.Fatalf("install URL = %s, want prefix %s", raw, want)
	}
	if got := parsed.Query().Get("state"); got != "state&value" {
		t.Fatalf("state = %q", got)
	}
	authorize, err := url.Parse(app.AuthorizeURL("state&value"))
	if err != nil {
		t.Fatal(err)
	}
	if authorize.Path != "/login/oauth/authorize" || authorize.Query().Get("client_id") != githubtest.ClientID ||
		authorize.Query().Get("state") != "state&value" {
		t.Fatalf("authorize URL = %s", authorize)
	}
}

func TestAuthorizeInstallationNeedsAnAdminOfTheAccount(t *testing.T) {
	t.Parallel()
	server, app := newApp(t)
	server.AddInstallation(installationID, "Acme")
	server.AddUserInstallation(installationID+1, "alice")
	server.AddCode("admin", "carol")
	server.SetRole("acme", "carol", "admin")
	server.AddCode("member", "dave")
	server.SetRole("acme", "dave", "member")
	server.AddCode("outsider", "erin")
	server.AddCode("alice", "Alice")

	installation, err := app.AuthorizeInstallation(t.Context(), "admin", installationID)
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	if installation.ID != installationID || installation.AccountLogin != "Acme" {
		t.Fatalf("installation = %+v", installation)
	}
	if _, err = app.AuthorizeInstallation(t.Context(), "alice", installationID+1); err != nil {
		t.Fatalf("personal account owner: %v", err)
	}
	for code, id := range map[string]int64{
		"member": installationID, "outsider": installationID, "admin": installationID + 1,
	} {
		if _, err = app.AuthorizeInstallation(t.Context(), code, id); !errors.Is(err, githubapp.ErrNotAdmin) {
			t.Errorf("%s on %d: err = %v, want ErrNotAdmin", code, id, err)
		}
	}
	_, err = app.AuthorizeInstallation(t.Context(), "expired", installationID)
	if err == nil || err.Error() != "exchange the GitHub code: The code passed is incorrect or expired." {
		t.Fatalf("bad code err = %v", err)
	}
}

func TestAppRequestsAreSignedWithTheAppKey(t *testing.T) {
	t.Parallel()
	server := githubtest.New(t)
	server.AddInstallation(installationID, "Acme")
	config := fakeConfig(server)
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	config.PrivateKey = other
	_, _, err = githubapp.New(config, http.DefaultClient).Repositories(t.Context(), installationID, 1)
	if status, _ := gitHubStatus(t, err); status != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", status)
	}
}

func TestSuspendedInstallationFailsWithGitHubsMessage(t *testing.T) {
	t.Parallel()
	server, app := newApp(t)
	server.AddInstallation(installationID, "Acme")
	server.Suspend(installationID)
	_, err := app.Repository(t.Context(), installationID, acmeWeb)
	status, message := gitHubStatus(t, err)
	if status != http.StatusForbidden || message != "This installation has been suspended" {
		t.Fatalf("status %d message %q", status, message)
	}
}

func TestRepositoriesPage(t *testing.T) {
	t.Parallel()
	server, app := newApp(t)
	repos := make([]*githubtest.Repo, 0, 101)
	for i := range 101 {
		repos = append(repos, &githubtest.Repo{FullName: "acme/r" + strconv.Itoa(i), DefaultBranch: mainBranch})
	}
	server.AddInstallation(installationID, "acme", repos...)

	first, more, err := app.Repositories(t.Context(), installationID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 100 || !more || first[0].FullName != "acme/r0" || first[0].DefaultBranch != mainBranch {
		t.Fatalf("first page: %d repos, more %v, first %+v", len(first), more, first[0])
	}
	second, more, err := app.Repositories(t.Context(), installationID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 1 || more || second[0].FullName != "acme/r100" {
		t.Fatalf("second page: %+v, more %v", second, more)
	}
}

func TestRepositoryReturnsGitHubsSpelling(t *testing.T) {
	t.Parallel()
	server, app := newApp(t)
	server.AddInstallation(
		installationID,
		"Acme",
		&githubtest.Repo{FullName: "Acme/Web", DefaultBranch: "trunk", Private: true},
	)

	repo, err := app.Repository(t.Context(), installationID, acmeWeb)
	if err != nil {
		t.Fatal(err)
	}
	if repo != (githubapp.Repository{FullName: "Acme/Web", DefaultBranch: "trunk", Private: true}) {
		t.Fatalf("repository = %+v", repo)
	}
	_, err = app.Repository(t.Context(), installationID, "acme/missing")
	if status, _ := gitHubStatus(t, err); status != http.StatusNotFound {
		t.Fatalf("missing repository status = %d", status)
	}
}

func TestBranchesAndBranchCommit(t *testing.T) {
	t.Parallel()
	server, app := newApp(t)
	server.AddInstallation(
		installationID,
		"acme",
		&githubtest.Repo{FullName: acmeWeb, Branches: map[string]githubtest.Commit{
			mainBranch:    {SHA: "1111111111111111111111111111111111111111", Message: "Ship it\n\nBody"},
			"feature/new": {SHA: "2222222222222222222222222222222222222222", Message: "Try it"},
		}},
	)

	branches, more, err := app.Branches(t.Context(), installationID, acmeWeb, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(branches, []string{"feature/new", mainBranch}) || more {
		t.Fatalf("branches = %v, more %v", branches, more)
	}

	commit, err := app.Branch(t.Context(), installationID, acmeWeb, "feature/new")
	if err != nil {
		t.Fatal(err)
	}
	if commit != (githubapp.Commit{SHA: "2222222222222222222222222222222222222222", Message: "Try it"}) {
		t.Fatalf("commit = %+v", commit)
	}
	_, err = app.Branch(t.Context(), installationID, acmeWeb, "gone")
	if status, message := gitHubStatus(t, err); status != http.StatusNotFound || message != "Branch not found" {
		t.Fatalf("missing branch: %d %q", status, message)
	}
}

func TestParseRepository(t *testing.T) {
	t.Parallel()
	for _, input := range []string{
		acmeWeb, " acme/web ", "acme/web.git", "https://github.com/acme/web", "http://github.com/acme/web/",
		"github.com/acme/web.git", "https://www.github.com/acme/web/tree/main/app",
	} {
		owner, name, err := githubapp.ParseRepository(input)
		if err != nil || owner != "acme" || name != "web" {
			t.Errorf("ParseRepository(%q) = %q, %q, %v", input, owner, name, err)
		}
	}
	for _, input := range []string{
		"", "acme", "acme/", "/web", "https://gitlab.com/acme/web", "acme/web/extra", "ac me/web", "acme/..",
	} {
		if _, _, err := githubapp.ParseRepository(input); !errors.Is(err, githubapp.ErrInvalidRepository) {
			t.Errorf("ParseRepository(%q) err = %v, want ErrInvalidRepository", input, err)
		}
	}
}

func TestArchiveFollowsTheRedirectWithoutTheToken(t *testing.T) {
	t.Parallel()
	server, app := newApp(t)
	server.AddInstallation(installationID, "acme", &githubtest.Repo{
		FullName: acmeWeb, Archives: map[string][]byte{"abc": []byte("synthetic archive")},
	})
	body, err := app.Archive(t.Context(), installationID, acmeWeb, "abc")
	if err != nil {
		t.Fatalf("archive: %v", err)
	}
	defer body.Close()
	data, err := io.ReadAll(body)
	if err != nil || string(data) != "synthetic archive" {
		t.Fatalf("archive = %q, %v", data, err)
	}
	if grants := server.Grants(); !slices.Equal(grants, []string{"web:contents"}) {
		t.Fatalf("token grants = %v, want one for web's contents only", grants)
	}
	_, err = app.Archive(t.Context(), installationID, "acme/gone", "abc")
	if status, _ := gitHubStatus(t, err); status != http.StatusNotFound {
		t.Fatalf("missing repository status = %d", status)
	}
}

// fakeConfig points the app at the fake host.
func fakeConfig(s *githubtest.Server) githubapp.Config {
	return githubapp.Config{
		AppID: githubtest.AppID, AppSlug: githubtest.AppSlug, PrivateKey: s.Key,
		ClientID: githubtest.ClientID, ClientSecret: githubtest.ClientSecret, APIURL: s.URL, WebURL: s.URL,
	}
}

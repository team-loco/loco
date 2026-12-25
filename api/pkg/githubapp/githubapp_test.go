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
	"strings"
	"testing"

	"github.com/team-loco/loco/api/pkg/githubapp"
	"github.com/team-loco/loco/internal/githubtest"
)

const (
	installationID = 7
	mainBranch     = "main"
	acmeWeb        = "acme/web"
	featureBranch  = "feature/new"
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

func TestUserInstallationsReportWhichAccountsTheUserAdministers(t *testing.T) {
	t.Parallel()
	server, app := newApp(t)
	server.AddInstallation(installationID, "Acme")
	server.SetRole("acme", "alice", "admin")
	server.AddInstallation(installationID+1, "initech")
	server.SetRole("initech", "alice", "member")
	server.AddInstallation(installationID+2, "globex")
	server.SetRole("globex", "alice", githubtest.RoleRefused)
	server.AddUserInstallation(installationID+3, "alice")
	// A repository collaborator of a personal account can access its installation.
	server.AddUserInstallation(installationID+4, "bob")
	server.SetRole("bob", "alice", "admin")
	server.AddInstallation(installationID+5, "stranger")
	server.AddInstallation(installationID+6, "umbrella")
	server.SetRole("umbrella", "alice", githubtest.RoleInvited)
	server.AddCode("code", "Alice")

	got, more, err := app.UserInstallations(t.Context(), "code")
	if err != nil {
		t.Fatal(err)
	}
	want := []githubapp.UserInstallation{
		{ID: installationID, AccountLogin: "Acme", Role: githubapp.RoleAdmin},
		{ID: installationID + 3, AccountLogin: "alice", Role: githubapp.RoleAdmin},
		{ID: installationID + 4, AccountLogin: "bob", Role: githubapp.RoleOther},
		{ID: installationID + 2, AccountLogin: "globex", Role: githubapp.RoleUnknown},
		{ID: installationID + 1, AccountLogin: "initech", Role: githubapp.RoleOther},
		{ID: installationID + 6, AccountLogin: "umbrella", Role: githubapp.RoleOther},
	}
	if !slices.Equal(got, want) || more {
		t.Fatalf("installations = %+v, more %v; want %+v", got, more, want)
	}
	if _, _, err = app.UserInstallations(t.Context(), "expired"); !errors.Is(err, githubapp.ErrBadCode) {
		t.Fatalf("unknown code err = %v, want ErrBadCode", err)
	}
}

func TestUserInstallationsFailWhenARoleLookupIsRateLimited(t *testing.T) {
	t.Parallel()
	server, app := newApp(t)
	server.AddInstallation(installationID, "Acme")
	server.SetRole("acme", "alice", githubtest.RoleThrottled)
	server.AddCode("code", "alice")

	_, _, err := app.UserInstallations(t.Context(), "code")
	if gitHubErr, ok := errors.AsType[*githubapp.Error](err); !ok || !gitHubErr.RateLimited {
		t.Fatalf("err = %v, want a rate limit", err)
	}
}

func TestUserInstallationsKeepTheNewestHundred(t *testing.T) {
	t.Parallel()
	server, app := newApp(t)
	const installed = 130
	for id := int64(1); id <= installed; id++ {
		org := "org-" + strconv.FormatInt(id, 10)
		server.AddInstallation(id, org)
		server.SetRole(org, "alice", "admin")
	}
	server.AddCode("code", "alice")

	got, more, err := app.UserInstallations(t.Context(), "code")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 100 || !more {
		t.Fatalf("%d installations, more %v; want 100 and more", len(got), more)
	}
	for _, installation := range got {
		if installation.ID <= installed-100 {
			t.Fatalf("installation %d is listed before newer ones", installation.ID)
		}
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
			featureBranch: {SHA: "2222222222222222222222222222222222222222", Message: "Try it"},
		}},
	)

	branches, more, err := app.Branches(t.Context(), installationID, acmeWeb, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(branches, []string{featureBranch, mainBranch}) || more {
		t.Fatalf("branches = %v, more %v", branches, more)
	}

	commit, err := app.Branch(t.Context(), installationID, acmeWeb, featureBranch)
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

func TestPullRequestAndFile(t *testing.T) {
	t.Parallel()
	server, app := newApp(t)
	const head = "3333333333333333333333333333333333333333"
	// Longer than one line of GitHub's base64, so decoding must drop its line breaks.
	file := "version: 1\npartial: web\n" + strings.Repeat("# padding\n", 10)
	server.AddInstallation(installationID, "acme", &githubtest.Repo{
		ID: 10, FullName: acmeWeb, Files: map[string]map[string]string{head: {"deploy/loco.yaml": file}},
		PullRequests: map[int32]githubtest.PullRequest{
			7: {State: stateOpen, HeadRef: featureBranch, HeadSHA: head, HeadRepoID: 10, BaseRef: mainBranch},
			8: {State: stateOpen, HeadRef: mainBranch, HeadRepoID: 11, BaseRef: mainBranch},
			9: {State: "closed", HeadRef: "gone", BaseRef: mainBranch},
		},
	})

	pr, err := app.PullRequest(t.Context(), installationID, acmeWeb, 7)
	if err != nil {
		t.Fatal(err)
	}
	if pr.Number != 7 || !pr.Open() || pr.Fork() || pr.Head.Ref != featureBranch || pr.Head.SHA != head ||
		pr.Base.Ref != mainBranch {
		t.Fatalf("pull request = %+v", pr)
	}
	for number, want := range map[int32]bool{8: true, 9: true} {
		other, prErr := app.PullRequest(t.Context(), installationID, acmeWeb, number)
		if prErr != nil {
			t.Fatal(prErr)
		}
		if other.Fork() != want {
			t.Errorf("pull request %d fork = %v, want %v (its head is in another or a deleted repository)",
				number, other.Fork(), want)
		}
	}

	got, err := app.File(t.Context(), installationID, acmeWeb, "deploy/loco.yaml", head)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != file {
		t.Fatalf("file = %q, want %q", got, file)
	}
	_, err = app.File(t.Context(), installationID, acmeWeb, "deploy/loco.yaml", mainBranch)
	if !githubapp.NotFound(err) {
		t.Fatalf("file at a ref without it: %v, want not found", err)
	}
}

// stateOpen is an open pull request's state.
const stateOpen = "open"

func TestSetCommentEditsOnlyTheAppsComment(t *testing.T) {
	t.Parallel()
	server, app := newApp(t)
	const marker = "<!-- loco:test -->"
	// More than a page of comments, the app's last, and someone else's that quotes the marker.
	comments := make([]githubtest.Comment, 0, 121)
	comments = append(comments, githubtest.Comment{ID: 1, Author: "octocat", Body: marker + "\nnot the app's"})
	for id := range int64(120) {
		comments = append(comments, githubtest.Comment{ID: 100 + id, Author: "octocat", Body: "lgtm"})
	}
	server.AddInstallation(installationID, "acme", &githubtest.Repo{
		ID: 10, FullName: acmeWeb,
		PullRequests: map[int32]githubtest.PullRequest{7: {State: stateOpen, BaseRef: mainBranch}},
		Comments:     map[int32][]githubtest.Comment{7: comments},
	})

	for _, body := range []string{"first", "second"} {
		if err := app.SetComment(t.Context(), installationID, acmeWeb, 7, marker, body); err != nil {
			t.Fatal(err)
		}
	}

	got := server.Comments(acmeWeb, 7)
	if len(got) != len(comments)+1 {
		t.Fatalf("%d comments, want the app's one added to the %d there were", len(got), len(comments))
	}
	if got[0].Body != comments[0].Body {
		t.Errorf("someone else's comment = %q, want it untouched", got[0].Body)
	}
	last := got[len(got)-1]
	if last.Author != githubtest.AppLogin || last.Body != marker+"\nsecond" {
		t.Errorf("app's comment = %+v, want one comment with the second body", last)
	}
	for _, grant := range server.Grants() {
		if grant != "web:pull_requests:write" {
			t.Errorf("grant %q, want only pull requests written, of only the repository", grant)
		}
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

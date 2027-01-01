// Package githubtest serves a fake GitHub with synthetic responses for the endpoints the API's
// GitHub App client calls, for the API's tests and the e2e tests. Nothing it returns was recorded
// from GitHub.
package githubtest

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	AppID        = 4242
	AppSlug      = "loco-test"
	ClientID     = "Iv1.synthetic"
	ClientSecret = "synthetic-secret"

	messageField       = "message"
	loginField         = "login"
	permissionMetadata = "metadata"
	permissionContents = "contents"
	permissionPulls    = "pull_requests"
	accessRead         = "read"
	accessWrite        = "write"
	commitField        = "commit"
	fullNameField      = "full_name"
	refField           = "ref"
	shaField           = "sha"

	invalidRequest = "Invalid request"
	notAccessible  = "Resource not accessible by integration"

	userTokenPrefix         = "user-"
	installationTokenPrefix = "inst-"
)

// Repo is a repository an installation can access. Archives maps a commit SHA to the gzipped
// tarball the host serves for it, Files a ref (a branch or SHA) to the files at it by path, and
// Comments a pull request's number to its comments, oldest first.
type Repo struct {
	ID            int64
	FullName      string
	DefaultBranch string
	Private       bool
	Branches      map[string]Commit
	Archives      map[string][]byte
	Files         map[string]map[string]string
	PullRequests  map[int32]PullRequest
	Comments      map[int32][]Comment
}

// Comment is a comment on a pull request. The server writes the app's as AppSlug[bot].
type Comment struct {
	ID     int64
	Author string
	Body   string
}

// AppLogin is the login GitHub shows for what the app writes.
const AppLogin = AppSlug + "[bot]"

// PullRequest is a pull request into the repository. HeadRepoID is the ID of the repository its
// head is in, another one's for a fork.
type PullRequest struct {
	State      string
	Draft      bool
	HeadRef    string
	HeadSHA    string
	HeadRepoID int64
	BaseRef    string
}

type Commit struct {
	SHA     string
	Message string
}

const (
	accountOrganization = "Organization"
	accountUser         = "User"
)

type installation struct {
	login       string
	accountType string
	suspended   bool
	repos       []*Repo
}

// Server is a fake GitHub API, OAuth and codeload host in one.
type Server struct {
	*httptest.Server
	Key *rsa.PrivateKey

	mu            sync.Mutex
	installations map[int64]*installation
	// codes maps an OAuth code to the login of the user who authorized the app.
	codes map[string]string
	// roles maps an organization login to its members' logins and roles, both lowercased.
	roles map[string]map[string]string
	// tokens maps each installation token the server issued to what it may read.
	tokens map[string]grant
	// OnArchive, when set before the server is shared, runs before each archive download is served.
	OnArchive func()
	// OnBranch, when set before the server is shared, runs before each read of one branch is served.
	OnBranch func()
	// throttled is how many more archive requests get a rate-limit refusal.
	throttled int
	// commentID is the ID of the last comment the server added.
	commentID int64
}

// Throttle refuses the next n archive requests for the rate limit, as GitHub does.
func (s *Server) Throttle(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.throttled = n
}

// New starts a server that the test's cleanup stops.
func New(t *testing.T) *Server {
	t.Helper()
	s, err := Start(t.Context(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// Start serves on addr until Close.
func Start(ctx context.Context, addr string) (*Server, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, fmt.Errorf("generate app key: %w", err)
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", addr, err)
	}
	s := &Server{
		Key:           key,
		installations: map[int64]*installation{},
		codes:         map[string]string{},
		roles:         map[string]map[string]string{},
		tokens:        map[string]grant{},
	}
	s.Server = &httptest.Server{
		Listener: listener,
		Config:   &http.Server{Handler: s.routes(), ReadHeaderTimeout: time.Minute},
	}
	s.Start()
	return s, nil
}

// PrivateKeyPEM is the app key as GitHub hands it out.
func (s *Server) PrivateKeyPEM() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(s.Key)}))
}

func (s *Server) AddInstallation(id int64, login string, repos ...*Repo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.installations[id] = &installation{login: login, accountType: accountOrganization, repos: repos}
}

// AddUserInstallation installs the app on the personal account login.
func (s *Server) AddUserInstallation(id int64, login string, repos ...*Repo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.installations[id] = &installation{login: login, accountType: accountUser, repos: repos}
}

// Remove uninstalls the app from installation id.
func (s *Server) Remove(id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.installations, id)
}

func (s *Server) Suspend(id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.installations[id].suspended = true
}

// AddCode makes code an OAuth code of the user login.
func (s *Server) AddCode(code, login string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.codes[code] = login
}

// RemoveCode makes code unusable, as GitHub does once it is exchanged.
func (s *Server) RemoveCode(code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.codes, code)
}

const (
	// RoleRefused is the role of a user in an organization that keeps the app from reading it.
	RoleRefused = "refused"
	// RoleInvited is the role of a user who has not accepted an invitation to own the organization.
	RoleInvited = "invited"
	// RoleThrottled is the role of a user whose role lookup GitHub refuses for its secondary rate limit.
	RoleThrottled = "throttled"
)

// SetRole makes the user login an active member of the organization org with role admin or member, or
// RoleRefused, RoleInvited or RoleThrottled.
func (s *Server) SetRole(org, login, role string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	org = strings.ToLower(org)
	if s.roles[org] == nil {
		s.roles[org] = map[string]string{}
	}
	s.roles[org][strings.ToLower(login)] = role
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /login/oauth/access_token", s.accessToken)
	mux.HandleFunc("GET /user", s.user(s.userAccount))
	mux.HandleFunc("GET /user/memberships/orgs/{org}", s.user(s.membership))
	mux.HandleFunc("GET /user/installations", s.user(s.userInstallations))
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", s.app(s.installationToken))
	mux.HandleFunc("GET /installation/repositories", s.installed(permissionMetadata, s.repositories))
	mux.HandleFunc("GET /repos/{owner}/{repo}", s.installed(permissionMetadata, s.repository))
	mux.HandleFunc("GET /repos/{owner}/{repo}/branches", s.installed(permissionContents, s.branches))
	mux.HandleFunc("GET /repos/{owner}/{repo}/branches/{branch...}", s.installed(permissionContents, s.branch))
	mux.HandleFunc("GET /repos/{owner}/{repo}/tarball/{sha}", s.installed(permissionContents, s.tarball))
	mux.HandleFunc("GET /repos/{owner}/{repo}/contents/{path...}", s.installed(permissionContents, s.contents))
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", s.installed(permissionPulls, s.pullRequest))
	mux.HandleFunc("GET /repos/{owner}/{repo}/issues/{number}/comments", s.installed(permissionPulls, s.comments))
	mux.HandleFunc("POST /repos/{owner}/{repo}/issues/{number}/comments",
		s.installed(permissionPulls, s.writes(s.addComment)))
	mux.HandleFunc("PATCH /repos/{owner}/{repo}/issues/comments/{id}",
		s.installed(permissionPulls, s.writes(s.editComment)))
	mux.HandleFunc("GET /codeload/{id}/{owner}/{repo}/{sha}", s.codeload)
	return mux
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		panic(err)
	}
}

func notFound(w http.ResponseWriter, message string) {
	writeJSON(w, http.StatusNotFound, map[string]string{messageField: message})
}

func (s *Server) accessToken(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("client_id") != ClientID || r.FormValue("client_secret") != ClientSecret {
		writeJSON(w, http.StatusOK, map[string]string{
			"error":             "incorrect_client_credentials",
			"error_description": "The client_id and/or client_secret passed are incorrect.",
		})
		return
	}
	code := r.FormValue("code")
	s.mu.Lock()
	_, known := s.codes[code]
	s.mu.Unlock()
	if !known {
		writeJSON(w, http.StatusOK, map[string]string{
			"error": "bad_verification_code", "error_description": "The code passed is incorrect or expired.",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"access_token": userTokenPrefix + code, "token_type": "bearer"})
}

func pathID(r *http.Request) int64 {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0
	}
	return id
}

func bearer(r *http.Request) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
}

// user authenticates the request with a user token and passes the user's login.
func (s *Server) user(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		code, isUser := strings.CutPrefix(bearer(r), userTokenPrefix)
		s.mu.Lock()
		login, known := s.codes[code]
		s.mu.Unlock()
		if !isUser || !known {
			writeJSON(w, http.StatusUnauthorized, map[string]string{messageField: "Bad credentials"})
			return
		}
		next(w, r, login)
	}
}

func (*Server) userAccount(w http.ResponseWriter, _ *http.Request, login string) {
	writeJSON(w, http.StatusOK, map[string]string{loginField: login})
}

// userInstallations lists the installations on the user's personal account and on the organizations
// they have a role in, oldest first.
func (s *Server) userInstallations(w http.ResponseWriter, r *http.Request, login string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	accessible := []map[string]any{}
	for _, id := range slices.Sorted(maps.Keys(s.installations)) {
		inst := s.installations[id]
		_, member := s.roles[strings.ToLower(inst.login)][strings.ToLower(login)]
		if member || strings.EqualFold(inst.login, login) {
			accessible = append(accessible, map[string]any{
				"id": id, "account": map[string]string{loginField: inst.login, "type": inst.accountType},
			})
		}
	}
	number, size := page(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"total_count": len(accessible), "installations": window(accessible, number, size),
	})
}

func (s *Server) membership(w http.ResponseWriter, r *http.Request, login string) {
	s.mu.Lock()
	role, ok := s.roles[strings.ToLower(r.PathValue("org"))][strings.ToLower(login)]
	s.mu.Unlock()
	if !ok {
		notFound(w, "Not Found")
		return
	}
	switch role {
	case RoleRefused:
		writeJSON(w, http.StatusForbidden, map[string]string{messageField: notAccessible})
		return
	case RoleThrottled:
		writeJSON(w, http.StatusForbidden, map[string]string{
			messageField: "You have exceeded a secondary rate limit. Please wait a few minutes before you try again.",
		})
		return
	}
	state := "active"
	if role == RoleInvited {
		state, role = "pending", "admin"
	}
	writeJSON(w, http.StatusOK, map[string]string{"state": state, "role": role})
}

// app authenticates the request as the app with a JWT signed by its key.
func (s *Server) app(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, err := jwt.ParseSigned(bearer(r), []jose.SignatureAlgorithm{jose.RS256})
		var claims jwt.Claims
		if err == nil {
			err = token.Claims(&s.Key.PublicKey, &claims)
		}
		if err != nil || claims.Issuer != strconv.Itoa(AppID) {
			writeJSON(
				w,
				http.StatusUnauthorized,
				map[string]string{messageField: "A JSON web token could not be decoded"},
			)
			return
		}
		next(w, r)
	}
}

// Grants lists the repositories and permission of each installation token issued, in order.
func (s *Server) Grants() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.tokens))
	for token, issued := range s.tokens {
		index, err := strconv.Atoi(strings.TrimPrefix(token, installationTokenPrefix))
		if err != nil {
			panic(err)
		}
		out[index] = strings.Join(issued.repositories, ",") + ":" + issued.permission
		if issued.write {
			out[index] += ":" + accessWrite
		}
	}
	return out
}

// grant is what an installation token may do: one installation, its repositories or only the
// named ones, and one permission, read or also written.
type grant struct {
	installation int64
	repositories []string
	permission   string
	write        bool
}

func (s *Server) installationToken(w http.ResponseWriter, r *http.Request) {
	var scope struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&scope); err != nil || len(scope.Permissions) != 1 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{messageField: invalidRequest})
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, ok := s.installations[pathID(r)]
	if !ok {
		notFound(w, "Not Found")
		return
	}
	if inst.suspended {
		writeJSON(w, http.StatusForbidden, map[string]string{messageField: "This installation has been suspended"})
		return
	}
	issued := grant{installation: pathID(r), repositories: scope.Repositories}
	for permission, access := range scope.Permissions {
		// Loco writes only its comment on a pull request.
		if access != accessRead && (access != accessWrite || permission != permissionPulls) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{messageField: "Loco only reads"})
			return
		}
		issued.permission, issued.write = permission, access == accessWrite
	}
	token := installationTokenPrefix + strconv.Itoa(len(s.tokens))
	s.tokens[token] = issued
	writeJSON(w, http.StatusCreated, map[string]string{"token": token})
}

// writes refuses a request whose token only reads.
func (s *Server) writes(
	next func(http.ResponseWriter, *http.Request, int64, *installation),
) func(http.ResponseWriter, *http.Request, int64, *installation) {
	return func(w http.ResponseWriter, r *http.Request, id int64, inst *installation) {
		s.mu.Lock()
		write := s.tokens[bearer(r)].write
		s.mu.Unlock()
		if !write {
			writeJSON(
				w,
				http.StatusForbidden,
				map[string]string{messageField: notAccessible},
			)
			return
		}
		next(w, r, id, inst)
	}
}

// installed authenticates the request with an installation token that reads permission, and the
// repository in the path when the route has one, and passes its installation.
func (s *Server) installed(
	permission string,
	next func(http.ResponseWriter, *http.Request, int64, *installation),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		issued, ok := s.tokens[bearer(r)]
		inst := s.installations[issued.installation]
		s.mu.Unlock()
		if !ok || inst == nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{messageField: "Bad credentials"})
			return
		}
		if !issued.reads(r.PathValue("repo")) || !issued.has(permission) {
			writeJSON(
				w,
				http.StatusForbidden,
				map[string]string{messageField: notAccessible},
			)
			return
		}
		next(w, r, issued.installation, inst)
	}
}

// reads reports whether the token reads repo: every repository of its installation when it names
// none, or one it names.
func (g grant) reads(repo string) bool {
	if repo == "" || len(g.repositories) == 0 {
		return true
	}
	return slices.ContainsFunc(g.repositories, func(name string) bool { return strings.EqualFold(name, repo) })
}

// has reports whether the token has permission; every token reads metadata.
func (g grant) has(permission string) bool {
	return permission == permissionMetadata || g.permission == permission
}

func repoJSON(repo *Repo) map[string]any {
	return map[string]any{fullNameField: repo.FullName, "default_branch": repo.DefaultBranch, "private": repo.Private}
}

func page(r *http.Request) (int, int) {
	number, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || number < 1 {
		number = 1
	}
	size, err := strconv.Atoi(r.URL.Query().Get("per_page"))
	if err != nil || size < 1 {
		size = 30
	}
	return number, size
}

func window[T any](items []T, number, size int) []T {
	start := min((number-1)*size, len(items))
	return items[start:min(start+size, len(items))]
}

func (s *Server) repositories(w http.ResponseWriter, r *http.Request, _ int64, inst *installation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	number, size := page(r)
	listed := window(inst.repos, number, size)
	repos := make([]map[string]any, 0, len(listed))
	for _, repo := range listed {
		repos = append(repos, repoJSON(repo))
	}
	writeJSON(w, http.StatusOK, map[string]any{"total_count": len(inst.repos), "repositories": repos})
}

// find matches the owner and name case-insensitively, as GitHub does.
func (inst *installation) find(r *http.Request) *Repo {
	name := r.PathValue("owner") + "/" + r.PathValue("repo")
	for _, repo := range inst.repos {
		if strings.EqualFold(repo.FullName, name) {
			return repo
		}
	}
	return nil
}

func (s *Server) repository(w http.ResponseWriter, r *http.Request, _ int64, inst *installation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	repo := inst.find(r)
	if repo == nil {
		notFound(w, "Not Found")
		return
	}
	writeJSON(w, http.StatusOK, repoJSON(repo))
}

func (s *Server) branches(w http.ResponseWriter, r *http.Request, _ int64, inst *installation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	repo := inst.find(r)
	if repo == nil {
		notFound(w, "Not Found")
		return
	}
	names := slices.Sorted(func(yield func(string) bool) {
		for name := range repo.Branches {
			if !yield(name) {
				return
			}
		}
	})
	number, size := page(r)
	out := []map[string]any{}
	for _, name := range window(names, number, size) {
		commit := map[string]string{shaField: repo.Branches[name].SHA}
		out = append(out, map[string]any{"name": name, commitField: commit})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) branch(w http.ResponseWriter, r *http.Request, _ int64, inst *installation) {
	if s.OnBranch != nil {
		s.OnBranch()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	repo := inst.find(r)
	if repo == nil {
		notFound(w, "Not Found")
		return
	}
	commit, ok := repo.Branches[r.PathValue("branch")]
	if !ok {
		notFound(w, "Branch not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name": r.PathValue("branch"),
		commitField: map[string]any{
			shaField: commit.SHA, commitField: map[string]string{messageField: commit.Message},
		},
	})
}

// tarball redirects to a download path that needs no Authorization header, as the host does.
func (s *Server) tarball(w http.ResponseWriter, r *http.Request, id int64, inst *installation) {
	s.mu.Lock()
	repo := inst.find(r)
	throttled := s.throttled > 0
	if throttled {
		s.throttled--
	}
	s.mu.Unlock()
	if throttled {
		w.Header().Set("Retry-After", "1")
		writeJSON(w, http.StatusTooManyRequests, map[string]string{messageField: "API rate limit exceeded"})
		return
	}
	if repo == nil {
		notFound(w, "Not Found")
		return
	}
	location := fmt.Sprintf("%s/codeload/%d/%s/%s", s.URL, id, repo.FullName, r.PathValue("sha"))
	http.Redirect(w, r, location, http.StatusFound)
}

func (s *Server) codeload(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "codeload takes no Authorization header", http.StatusBadRequest)
		return
	}
	if s.OnArchive != nil {
		s.OnArchive()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	inst := s.installations[pathID(r)]
	var archive []byte
	if inst != nil {
		if repo := inst.find(r); repo != nil {
			archive = repo.Archives[r.PathValue("sha")]
		}
	}
	if archive == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/x-gzip")
	if _, err := w.Write(archive); err != nil {
		panic(err)
	}
}

// UpdateRepo changes the repository fullName of every installation that reads it, under the
// server's lock.
func (s *Server) UpdateRepo(fullName string, update func(*Repo)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, inst := range s.installations {
		for _, repo := range inst.repos {
			if strings.EqualFold(repo.FullName, fullName) {
				update(repo)
			}
		}
	}
}

// contents serves a file at the ref the query names, base64-encoded with a line break every 60
// characters, as GitHub does.
func (s *Server) contents(w http.ResponseWriter, r *http.Request, _ int64, inst *installation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	repo := inst.find(r)
	if repo == nil {
		notFound(w, "Not Found")
		return
	}
	files, path := repo.Files[r.URL.Query().Get("ref")], r.PathValue("path")
	content, ok := files[path]
	if !ok && directoryIn(files, path) {
		writeJSON(w, http.StatusOK, []map[string]any{{"type": "file"}})
		return
	}
	if !ok {
		notFound(w, "Not Found")
		return
	}
	if len(content) > MaxFileContentBytes {
		writeJSON(w, http.StatusOK, map[string]any{"encoding": "none", "content": ""})
		return
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(content))
	var lines []string
	for len(encoded) > base64LineLength {
		lines, encoded = append(lines, encoded[:base64LineLength]), encoded[base64LineLength:]
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"encoding": "base64", "content": strings.Join(append(lines, encoded), "\n") + "\n",
	})
}

const base64LineLength = 60

// MaxFileContentBytes is the largest file whose content GitHub's contents API sends; a larger one
// comes with the encoding none and no content.
const MaxFileContentBytes = 1 << 20

// directoryIn reports whether path is a directory of files, which GitHub's contents API lists.
func directoryIn(files map[string]string, path string) bool {
	for name := range files {
		if strings.HasPrefix(name, path+"/") {
			return true
		}
	}
	return false
}

func (s *Server) pullRequest(w http.ResponseWriter, r *http.Request, _ int64, inst *installation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	repo := inst.find(r)
	number, err := strconv.ParseInt(r.PathValue("number"), 10, 32)
	if repo == nil || err != nil {
		notFound(w, "Not Found")
		return
	}
	pr, ok := repo.PullRequests[int32(number)]
	if !ok {
		notFound(w, "Not Found")
		return
	}
	head := map[string]any{refField: pr.HeadRef, shaField: pr.HeadSHA, "repo": nil}
	if pr.HeadRepoID != 0 {
		head["repo"] = map[string]any{"id": pr.HeadRepoID}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"number": number, "state": pr.State, "draft": pr.Draft, "head": head,
		"base": map[string]any{refField: pr.BaseRef, "repo": map[string]any{"id": repo.ID}},
	})
}

// Comments are the comments on the pull request number of the repository fullName, oldest first.
func (s *Server) Comments(fullName string, number int32) []Comment {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, inst := range s.installations {
		for _, repo := range inst.repos {
			if strings.EqualFold(repo.FullName, fullName) {
				return slices.Clone(repo.Comments[number])
			}
		}
	}
	return nil
}

// comments lists a pull request's comments a page at a time, as GitHub does.
func (s *Server) comments(w http.ResponseWriter, r *http.Request, _ int64, inst *installation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	repo, number, ok := pullRequestOf(r, inst)
	if !ok {
		notFound(w, "Not Found")
		return
	}
	pageNumber, size := page(r)
	listed := window(repo.Comments[number], pageNumber, size)
	out := make([]map[string]any, 0, len(listed))
	for _, comment := range listed {
		out = append(out, map[string]any{
			"id": comment.ID, "body": comment.Body, "user": map[string]any{loginField: comment.Author},
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) addComment(w http.ResponseWriter, r *http.Request, _ int64, inst *installation) {
	var in struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{messageField: invalidRequest})
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	repo, number, ok := pullRequestOf(r, inst)
	if !ok {
		notFound(w, "Not Found")
		return
	}
	s.commentID++
	if repo.Comments == nil {
		repo.Comments = map[int32][]Comment{}
	}
	repo.Comments[number] = append(repo.Comments[number], Comment{ID: s.commentID, Author: AppLogin, Body: in.Body})
	writeJSON(w, http.StatusCreated, map[string]any{"id": s.commentID})
}

func (s *Server) editComment(w http.ResponseWriter, r *http.Request, _ int64, inst *installation) {
	var in struct {
		Body string `json:"body"`
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || json.NewDecoder(r.Body).Decode(&in) != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{messageField: invalidRequest})
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if repo := inst.find(r); repo != nil {
		for _, comments := range repo.Comments {
			for i := range comments {
				// GitHub lets an app edit only what it wrote.
				if comments[i].ID == id && comments[i].Author == AppLogin {
					comments[i].Body = in.Body
					writeJSON(w, http.StatusOK, map[string]any{"id": id})
					return
				}
			}
		}
	}
	notFound(w, "Not Found")
}

// pullRequestOf is the repository and pull request the path names, if the installation reads it.
func pullRequestOf(r *http.Request, inst *installation) (*Repo, int32, bool) {
	repo := inst.find(r)
	number, err := strconv.ParseInt(r.PathValue("number"), 10, 32)
	if repo == nil || err != nil {
		return nil, 0, false
	}
	_, ok := repo.PullRequests[int32(number)]
	return repo, int32(number), ok
}

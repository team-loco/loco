// Package githubapp calls GitHub as the Loco GitHub App: as the app itself, as one of its
// installations, and as a user who authorized it.
package githubapp

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/sync/errgroup"
)

const (
	// pageSize is the most items GitHub returns per page.
	pageSize = 100
	// GitHub rejects an app JWT that expires more than ten minutes out; issuing it a minute in the
	// past absorbs clock drift.
	jwtLifetime = 9 * time.Minute
	jwtBackdate = time.Minute

	apiVersion       = "2022-11-28"
	maxErrorBodySize = 64 << 10
	maxBodySize      = 8 << 20
	maxRedirects     = 10

	accountUser = "User"

	permissionMetadata = "metadata"
	permissionContents = "contents"
	// permissionPullRequests reads pull requests, and writes the app's comment on them; GitHub
	// sends pull_request events only to an app that has it.
	permissionPullRequests = "pull_requests"
	accessRead             = "read"
	accessWrite            = "write"
	// commentsPerPage is the most comments GitHub lists in one page.
	commentsPerPage = 100
	orgAdmin        = "admin"
	stateActive     = "active"
	// codeRefused is the error GitHub's code exchange answers an unusable code with.
	codeRefused = "bad_verification_code"

	// maxInstallationPages bounds the pages of a user's installations one authorization reads.
	maxInstallationPages = 10
	// maxAccounts bounds the accounts, and so the role lookups, of one authorization.
	maxAccounts = 100
	// roleLookups is how many of an authorization's role lookups run at once.
	roleLookups = 10
)

var (
	// ErrBadCode means GitHub refused the OAuth code: it was used before, expired, or never issued.
	ErrBadCode = errors.New("GitHub refused the authorization code")
	// ErrInvalidRepository means the text names no repository: neither OWNER/REPO nor a github.com URL.
	ErrInvalidRepository = errors.New("name a repository as OWNER/REPO or a github.com URL")

	errTooManyRedirects = errors.New("GitHub redirected the download too many times")
	// errUnexpectedResponse is an answer GitHub gives again to the same request, but in a shape
	// the app cannot read: a directory or a file over 1 MB where a file was asked for.
	errUnexpectedResponse = errors.New("GitHub sent an unexpected response")

	ownerPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
	namePattern  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
)

// Config identifies the app. APIURL and WebURL point at GitHub, or GitHub Enterprise.
type Config struct {
	AppID        int64
	AppSlug      string
	PrivateKey   *rsa.PrivateKey
	ClientID     string
	ClientSecret string
	APIURL       string
	WebURL       string
	// WebhookSecret signs the app's webhook deliveries; empty turns push-to-deploy off.
	WebhookSecret string
}

// Error is a request GitHub answered with an error status, and the message it gave.
type Error struct {
	Status  int
	Message string
	// RateLimited is set when GitHub refused the request for the rate limit.
	RateLimited bool
}

// Retryable reports whether the same request can succeed later: a timeout, the rate limit or a GitHub fault.
func (e *Error) Retryable() bool {
	return e.RateLimited || e.Status >= http.StatusInternalServerError ||
		e.Status == http.StatusRequestTimeout || e.Status == http.StatusTooManyRequests
}

func (e *Error) Error() string {
	return fmt.Sprintf("GitHub answered %d: %s", e.Status, e.Message)
}

type Installation struct {
	ID           int64  `json:"id"`
	AccountLogin string `json:"accountLogin"`
}

// UserInstallation is an installation a user can access, and their role in the account it is on.
type UserInstallation struct {
	Installation

	Role AccountRole `json:"role"`
}

// AccountRole is what GitHub answered about a user's role in an account.
type AccountRole string

const (
	// RoleAdmin is a user on their personal account, or an active admin of an organization.
	RoleAdmin AccountRole = "admin"
	// RoleOther is any other user, such as an organization's member or a repository's collaborator.
	RoleOther AccountRole = "other"
	// RoleUnknown means GitHub refused to tell the app.
	RoleUnknown AccountRole = "unknown"
)

type Repository struct {
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private"`
}

type Commit struct {
	SHA     string
	Message string
}

// App calls GitHub. Each installation call creates a new installation token, which GitHub
// expires after an hour; none is kept.
type App struct {
	config Config
	client *http.Client
}

func New(config Config, client *http.Client) *App {
	return &App{config: config, client: client}
}

// InstallURL is GitHub's page that installs the app; GitHub sends state back to the setup URL.
func (a *App) InstallURL(state string) string {
	return a.config.WebURL + "/apps/" + url.PathEscape(a.config.AppSlug) + "/installations/new?" +
		url.Values{"state": {state}}.Encode()
}

// AuthorizeURL is GitHub's page where a user authorizes the app; GitHub sends state and a code to the callback URL.
func (a *App) AuthorizeURL(state string) string {
	return a.config.WebURL + "/login/oauth/authorize?" +
		url.Values{"client_id": {a.config.ClientID}, "state": {state}}.Encode()
}

// UserInstallations exchanges the OAuth code from a user's authorization of the app for their token,
// and returns the installations they can access, by account name: the newest maxAccounts of those in
// the first maxInstallationPages. The bool reports that the user can access others. The token is
// dropped when it returns.
func (a *App) UserInstallations(ctx context.Context, code string) ([]UserInstallation, bool, error) {
	token, err := a.exchange(ctx, code)
	if err != nil {
		return nil, false, err
	}
	var user struct {
		Login string `json:"login"`
	}
	if err = a.get(ctx, token, "/user", &user); err != nil {
		return nil, false, err
	}
	installed, more, err := a.userInstallations(ctx, token)
	if err != nil {
		return nil, false, err
	}

	// An app the user installed a moment ago has the highest ID, so the cut keeps it.
	slices.SortFunc(installed, func(x, y userInstallation) int { return cmp.Compare(y.ID, x.ID) })
	if len(installed) > maxAccounts {
		installed, more = installed[:maxAccounts], true
	}
	out := make([]UserInstallation, len(installed))
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(roleLookups)
	for i, installation := range installed {
		account := installation.Account
		out[i].Installation = Installation{ID: installation.ID, AccountLogin: account.Login}
		if account.Type == accountUser {
			out[i].Role = RoleOther
			if strings.EqualFold(user.Login, account.Login) {
				out[i].Role = RoleAdmin
			}
			continue
		}
		group.Go(func() error {
			role, roleErr := a.orgRole(groupCtx, token, account.Login)
			out[i].Role = role
			return roleErr
		})
	}
	if err = group.Wait(); err != nil {
		return nil, false, err
	}
	slices.SortFunc(out, func(x, y UserInstallation) int {
		return strings.Compare(strings.ToLower(x.AccountLogin), strings.ToLower(y.AccountLogin))
	})
	return out, more, nil
}

// userInstallation is an installation as GitHub lists it.
type userInstallation struct {
	ID      int64 `json:"id"`
	Account struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"account"`
}

// userInstallations reads up to maxInstallationPages of the installations the user can access, and
// reports whether more follow.
func (a *App) userInstallations(ctx context.Context, userToken string) ([]userInstallation, bool, error) {
	var installed []userInstallation
	for page := 1; page <= maxInstallationPages; page++ {
		var body struct {
			TotalCount    int                `json:"total_count"`
			Installations []userInstallation `json:"installations"`
		}
		path := fmt.Sprintf("/user/installations?per_page=%d&page=%d", pageSize, page)
		if err := a.get(ctx, userToken, path, &body); err != nil {
			return nil, false, err
		}
		for _, installation := range body.Installations {
			// An enterprise account has no login, and no repositories to deploy from.
			if installation.Account.Login != "" {
				installed = append(installed, installation)
			}
		}
		if page*pageSize >= body.TotalCount {
			return installed, false, nil
		}
	}
	return installed, true, nil
}

// orgRole looks up the user's role in the organization. GitHub refuses it with a 403 when the
// organization blocks the app, has not accepted its Members permission, or does not allow its IP address.
func (a *App) orgRole(ctx context.Context, userToken, org string) (AccountRole, error) {
	var membership struct {
		State string `json:"state"`
		Role  string `json:"role"`
	}
	err := a.get(ctx, userToken, "/user/memberships/orgs/"+url.PathEscape(org), &membership)
	if NotFound(err) {
		return RoleOther, nil
	}
	gitHubErr, ok := errors.AsType[*Error](err)
	forbidden := ok && gitHubErr.Status == http.StatusForbidden
	if forbidden && !gitHubErr.Retryable() {
		slog.WarnContext(ctx, "GitHub refused an organization role", "org", org, "message", gitHubErr.Message)
		return RoleUnknown, nil
	}
	if err != nil {
		return "", err
	}
	if membership.State == stateActive && membership.Role == orgAdmin {
		return RoleAdmin, nil
	}
	return RoleOther, nil
}

// Repositories returns one page of the repositories the installation can access, and whether more follow.
func (a *App) Repositories(ctx context.Context, installationID int64, page int) ([]Repository, bool, error) {
	token, err := a.installationToken(ctx, installationID, "", permissionMetadata)
	if err != nil {
		return nil, false, err
	}
	var body struct {
		TotalCount   int          `json:"total_count"`
		Repositories []Repository `json:"repositories"`
	}
	path := fmt.Sprintf("/installation/repositories?per_page=%d&page=%d", pageSize, page)
	if err = a.get(ctx, token, path, &body); err != nil {
		return nil, false, err
	}
	return body.Repositories, page*pageSize < body.TotalCount, nil
}

// Repository returns the repository OWNER/REPO names, as GitHub spells it.
func (a *App) Repository(ctx context.Context, installationID int64, fullName string) (Repository, error) {
	token, err := a.installationToken(ctx, installationID, fullName, permissionMetadata)
	if err != nil {
		return Repository{}, err
	}
	var repo Repository
	if err = a.get(ctx, token, "/repos/"+fullName, &repo); err != nil {
		return Repository{}, err
	}
	return repo, nil
}

// Branches returns one page of the repository's branch names, and whether more follow.
func (a *App) Branches(ctx context.Context, installationID int64, fullName string, page int) ([]string, bool, error) {
	token, err := a.installationToken(ctx, installationID, fullName, permissionContents)
	if err != nil {
		return nil, false, err
	}
	var body []struct {
		Name string `json:"name"`
	}
	path := fmt.Sprintf("/repos/%s/branches?per_page=%d&page=%d", fullName, pageSize, page)
	if err = a.get(ctx, token, path, &body); err != nil {
		return nil, false, err
	}
	names := make([]string, 0, len(body))
	for _, branch := range body {
		names = append(names, branch.Name)
	}
	return names, len(body) == pageSize, nil
}

// Branch returns the commit the branch points at.
func (a *App) Branch(ctx context.Context, installationID int64, fullName, branch string) (Commit, error) {
	token, err := a.installationToken(ctx, installationID, fullName, permissionContents)
	if err != nil {
		return Commit{}, err
	}
	var body struct {
		Commit struct {
			SHA    string `json:"sha"`
			Commit struct {
				Message string `json:"message"`
			} `json:"commit"`
		} `json:"commit"`
	}
	if err = a.get(ctx, token, "/repos/"+fullName+"/branches/"+escapePath(branch), &body); err != nil {
		return Commit{}, err
	}
	return Commit{SHA: body.Commit.SHA, Message: body.Commit.Commit.Message}, nil
}

// PullRequest is the state of a pull request that its preview follows.
type PullRequest struct {
	Number int32  `json:"number"`
	State  string `json:"state"`
	Draft  bool   `json:"draft"`
	Head   struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			ID int64 `json:"id"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		Repo struct {
			ID int64 `json:"id"`
		} `json:"repo"`
	} `json:"base"`
}

// Fork reports whether the pull request's head is in another repository, or in one GitHub has
// since deleted.
func (p PullRequest) Fork() bool {
	return p.Head.Repo == nil || p.Head.Repo.ID != p.Base.Repo.ID
}

// Open reports whether the pull request is open.
func (p PullRequest) Open() bool {
	return p.State == "open"
}

// PullRequest returns the pull request NUMBER of the repository OWNER/REPO, as it is now.
func (a *App) PullRequest(
	ctx context.Context, installationID int64, fullName string, number int32,
) (PullRequest, error) {
	token, err := a.installationToken(ctx, installationID, fullName, permissionPullRequests)
	if err != nil {
		return PullRequest{}, err
	}
	var pr PullRequest
	if err = a.get(ctx, token, fmt.Sprintf("/repos/%s/pulls/%d", fullName, number), &pr); err != nil {
		return PullRequest{}, err
	}
	return pr, nil
}

// File returns the content of the file at path in the repository at ref. A missing file fails
// with a 404 Error.
func (a *App) File(ctx context.Context, installationID int64, fullName, path, ref string) ([]byte, error) {
	token, err := a.installationToken(ctx, installationID, fullName, permissionContents)
	if err != nil {
		return nil, err
	}
	var body struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	query := "/repos/" + fullName + "/contents/" + escapePath(path) + "?ref=" + url.QueryEscape(ref)
	if err = a.get(ctx, token, query, &body); err != nil {
		return nil, err
	}
	if body.Encoding != "base64" {
		return nil, fmt.Errorf("%w: %s comes in the encoding %q", errUnexpectedResponse, path, body.Encoding)
	}
	content, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(body.Content, "\n", ""))
	if err != nil {
		return nil, fmt.Errorf("%w: decode %s: %w", errUnexpectedResponse, path, err)
	}
	return content, nil
}

// SetComment makes the app's comment on the pull request NUMBER of OWNER/REPO that starts with
// marker read marker and then body, adding the comment when the pull request has none. Comments
// by anyone else are left alone, even one that starts with marker.
func (a *App) SetComment(
	ctx context.Context, installationID int64, fullName string, number int32, marker, body string,
) error {
	return a.writeComment(ctx, installationID, fullName, number, marker, body, true)
}

// UpdateComment rewrites the app's comment that starts with marker as SetComment does, and adds
// none when the pull request has none.
func (a *App) UpdateComment(
	ctx context.Context, installationID int64, fullName string, number int32, marker, body string,
) error {
	return a.writeComment(ctx, installationID, fullName, number, marker, body, false)
}

func (a *App) writeComment(
	ctx context.Context, installationID int64, fullName string, number int32, marker, body string, add bool,
) error {
	token, err := a.scopedToken(ctx, installationID, fullName, permissionPullRequests, accessWrite)
	if err != nil {
		return err
	}
	id, err := a.findComment(ctx, token, fullName, number, marker)
	if err != nil {
		return err
	}
	if id == 0 && !add {
		return nil
	}
	comment := map[string]string{"body": marker + "\n" + body}
	var out struct{}
	if id == 0 {
		return a.send(ctx, http.MethodPost, token,
			fmt.Sprintf("/repos/%s/issues/%d/comments", fullName, number), comment, &out)
	}
	return a.send(ctx, http.MethodPatch, token,
		fmt.Sprintf("/repos/%s/issues/comments/%d", fullName, id), comment, &out)
}

// findComment is the ID of the app's comment on the pull request that starts with marker, or 0.
func (a *App) findComment(ctx context.Context, token, fullName string, number int32, marker string) (int64, error) {
	author := a.config.AppSlug + "[bot]"
	for page := 1; ; page++ {
		var comments []struct {
			ID   int64  `json:"id"`
			Body string `json:"body"`
			User struct {
				Login string `json:"login"`
			} `json:"user"`
		}
		path := fmt.Sprintf("/repos/%s/issues/%d/comments?per_page=%d&page=%d", fullName, number, commentsPerPage, page)
		if err := a.get(ctx, token, path, &comments); err != nil {
			return 0, err
		}
		for _, comment := range comments {
			if comment.User.Login == author && strings.HasPrefix(comment.Body, marker) {
				return comment.ID, nil
			}
		}
		if len(comments) < commentsPerPage {
			return 0, nil
		}
	}
}

// Permanent reports whether GitHub answers the same request the same way again: a refusal that
// is not for the rate limit, a timeout or a GitHub fault, or an answer the app cannot read.
func Permanent(err error) bool {
	if githubErr, ok := errors.AsType[*Error](err); ok {
		return !githubErr.Retryable()
	}
	return errors.Is(err, errUnexpectedResponse)
}

// NotFound reports whether err is GitHub answering that what was asked for does not exist.
func NotFound(err error) bool {
	githubErr, ok := errors.AsType[*Error](err)
	return ok && githubErr.Status == http.StatusNotFound
}

// Archive opens the gzipped tarball of the commit, following GitHub's redirect to its download
// host. The caller closes it. Only ctx bounds the download.
func (a *App) Archive(ctx context.Context, installationID int64, fullName, sha string) (io.ReadCloser, error) {
	token, err := a.installationToken(ctx, installationID, fullName, permissionContents)
	if err != nil {
		return nil, err
	}
	req, err := a.request(ctx, http.MethodGet, token, "/repos/"+fullName+"/tarball/"+url.PathEscape(sha))
	if err != nil {
		return nil, err
	}
	// The redirect URL carries its own short-lived token; the installation token stays with GitHub's API.
	downloads := &http.Client{Transport: a.client.Transport, CheckRedirect: dropToken}
	resp, err := downloads.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download from GitHub: %w", err)
	}
	if resp.StatusCode >= http.StatusBadRequest {
		defer resp.Body.Close()
		return nil, responseError(resp)
	}
	return resp.Body, nil
}

func dropToken(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return errTooManyRedirects
	}
	req.Header.Del("Authorization")
	return nil
}

// ParseRepository reads OWNER/REPO, or a github.com URL of a repository or a page inside one.
func ParseRepository(text string) (string, string, error) {
	text = strings.TrimSpace(text)
	parts := strings.Split(text, "/")
	if rest, isURL := cutGitHubHost(text); isURL {
		parts = strings.Split(strings.Trim(rest, "/"), "/")
		if len(parts) > 2 {
			parts = parts[:2]
		}
	}
	if len(parts) != 2 {
		return "", "", ErrInvalidRepository
	}
	owner, name := parts[0], strings.TrimSuffix(parts[1], ".git")
	if !ownerPattern.MatchString(owner) || !namePattern.MatchString(name) || name == "." || name == ".." {
		return "", "", ErrInvalidRepository
	}
	return owner, name, nil
}

func cutGitHubHost(text string) (string, bool) {
	for _, scheme := range []string{"https://", "http://", ""} {
		for _, host := range []string{"github.com/", "www.github.com/"} {
			if rest, ok := strings.CutPrefix(text, scheme+host); ok {
				return rest, true
			}
		}
	}
	return "", false
}

func escapePath(branch string) string {
	segments := strings.Split(branch, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return strings.Join(segments, "/")
}

func (a *App) exchange(ctx context.Context, code string) (string, error) {
	form := url.Values{"client_id": {a.config.ClientID}, "client_secret": {a.config.ClientSecret}, "code": {code}}
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, a.config.WebURL+"/login/oauth/access_token", strings.NewReader(form.Encode()),
	)
	if err != nil {
		return "", fmt.Errorf("build the GitHub code exchange: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var body struct {
		AccessToken      string `json:"access_token"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	if err = a.do(req, &body); err != nil {
		return "", fmt.Errorf("exchange the GitHub code: %w", err)
	}
	if body.Error == codeRefused {
		return "", ErrBadCode
	}
	if body.AccessToken == "" {
		return "", fmt.Errorf("exchange the GitHub code: %s", body.ErrorDescription)
	}
	return body.AccessToken, nil
}

func (a *App) appToken() (string, error) {
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.RS256, Key: a.config.PrivateKey},
		(&jose.SignerOptions{}).WithType("JWT"),
	)
	if err != nil {
		return "", fmt.Errorf("create the GitHub App signer: %w", err)
	}
	now := time.Now()
	token, err := jwt.Signed(signer).Claims(jwt.Claims{
		Issuer:   strconv.FormatInt(a.config.AppID, 10),
		IssuedAt: jwt.NewNumericDate(now.Add(-jwtBackdate)),
		Expiry:   jwt.NewNumericDate(now.Add(jwtLifetime)),
	}).Serialize()
	if err != nil {
		return "", fmt.Errorf("sign the GitHub App token: %w", err)
	}
	return token, nil
}

// installationToken mints a token that reads only permission, of only the repository OWNER/REPO
// names, or of every repository the installation can access when fullName is empty.
func (a *App) installationToken(
	ctx context.Context,
	installationID int64,
	fullName, permission string,
) (string, error) {
	return a.scopedToken(ctx, installationID, fullName, permission, accessRead)
}

// scopedToken mints a token with only access to permission, of only the repository OWNER/REPO
// names, or of every repository the installation can access when fullName is empty.
func (a *App) scopedToken(
	ctx context.Context,
	installationID int64,
	fullName, permission, access string,
) (string, error) {
	appToken, err := a.appToken()
	if err != nil {
		return "", err
	}
	scope := tokenScope{Permissions: map[string]string{permission: access}}
	if fullName != "" {
		_, name, _ := strings.Cut(fullName, "/")
		scope.Repositories = []string{name}
	}
	var body struct {
		Token string `json:"token"`
	}
	path := fmt.Sprintf("/app/installations/%d/access_tokens", installationID)
	if err = a.send(ctx, http.MethodPost, appToken, path, scope, &body); err != nil {
		return "", err
	}
	return body.Token, nil
}

// tokenScope narrows an installation token, as GitHub's access token request takes it.
type tokenScope struct {
	Repositories []string          `json:"repositories,omitempty"`
	Permissions  map[string]string `json:"permissions"`
}

// send makes a request whose body is in encoded as JSON.
func (a *App) send(ctx context.Context, method, token, path string, in, out any) error {
	encoded, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("encode GitHub request: %w", err)
	}
	req, err := a.request(ctx, method, token, path)
	if err != nil {
		return err
	}
	req.Body = io.NopCloser(bytes.NewReader(encoded))
	req.ContentLength = int64(len(encoded))
	req.Header.Set("Content-Type", "application/json")
	return a.do(req, out)
}

func (a *App) get(ctx context.Context, token, path string, out any) error {
	req, err := a.request(ctx, http.MethodGet, token, path)
	if err != nil {
		return err
	}
	return a.do(req, out)
}

func (a *App) request(ctx context.Context, method, token, path string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, a.config.APIURL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("build GitHub request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Github-Api-Version", apiVersion)
	return req, nil
}

func (a *App) do(req *http.Request, out any) error {
	req.Header.Set("Accept", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("call GitHub: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusBadRequest {
		return responseError(resp)
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, maxBodySize)).Decode(out)
	if malformedJSON(err) {
		return fmt.Errorf("%w: decode GitHub response: %w", errUnexpectedResponse, err)
	}
	if err != nil {
		return fmt.Errorf("decode GitHub response: %w", err)
	}
	return nil
}

// malformedJSON reports whether a decode failed on what GitHub sent, not on reading it.
func malformedJSON(err error) bool {
	if _, syntax := errors.AsType[*json.SyntaxError](err); syntax {
		return true
	}
	_, wrongType := errors.AsType[*json.UnmarshalTypeError](err)
	return wrongType
}

func responseError(resp *http.Response) error {
	var body struct {
		Message string `json:"message"`
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodySize))
	if err != nil || json.Unmarshal(data, &body) != nil || body.Message == "" {
		body.Message = http.StatusText(resp.StatusCode)
	}
	// A secondary rate limit can come without either header, and only its message tells.
	rateLimited := resp.Header.Get("X-Ratelimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "" ||
		strings.Contains(strings.ToLower(body.Message), "rate limit")
	return &Error{Status: resp.StatusCode, Message: body.Message, RateLimited: rateLimited}
}

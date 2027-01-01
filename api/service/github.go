package service

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strconv"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/exposedport"
	"github.com/team-loco/loco/api/pkg/githubapp"
	githubv1 "github.com/team-loco/loco/gen/go/loco/github/v1"
	"github.com/team-loco/loco/internal/bearer"
	"github.com/team-loco/loco/internal/rpcerr"
)

const (
	// gitHubInstallTTL is how long a connection waits for its next step, on GitHub or in the dashboard.
	gitHubInstallTTL = 10 * time.Minute
	gitHubRootFolder = "."
	// maxInstallationSources is how many services and jobs ListInstallationSources names.
	maxInstallationSources = 50
)

var (
	errGitHubNotConfigured = errors.New("GitHub is not configured on this server")
	errGitHubInstallGone   = rpcerr.NewCoded(
		connect.CodeFailedPrecondition, "the GitHub connection expired or was already completed; start it again",
	)
	errGitHubNotAdmin = rpcerr.NewCoded(
		connect.CodePermissionDenied, "only an admin of the GitHub account the app is installed on can connect it",
	)
	errGitHubInstallationNotFound = rpcerr.NewCoded(connect.CodeNotFound, "GitHub installation not found")
	errGitHubPageToken            = rpcerr.NewCoded(connect.CodeInvalidArgument, "invalid page_token")
	errManagedGitHubSource        = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"loco.yaml manages this resource, so its repository changes only in the file",
	)
)

// GitHubServer connects organizations to the GitHub App and saves the repositories services build from.
type GitHubServer struct {
	db      *pgxpool.Pool
	queries genDb.Querier
	authz   *authz.Authorizer
	// app is nil when the server has no GitHub App.
	app   *githubapp.App
	state authStore
}

func NewGitHubServer(db *pgxpool.Pool, queries genDb.Querier, app *githubapp.App) *GitHubServer {
	return &GitHubServer{
		db:      db,
		queries: queries,
		authz:   authz.New(queries),
		app:     app,
		state:   pgAuthStore{pool: db, queries: queries, maxSignIns: maxAuthStates},
	}
}

// pendingInstallation is the connection a user is making; each user has at most one, which a new start
// replaces. It moves through three states:
//   - started: Authorized is nil.
//   - authorized: Authorized holds what GitHub answered. Each new OAuth code replaces it.
//   - completed: the entry is gone, as it is once it expires.
type pendingInstallation struct {
	OrgID      uuid.UUID            `json:"orgId"`
	StateHash  string               `json:"stateHash"`
	Authorized *gitHubAuthorization `json:"authorized,omitempty"`
}

// gitHubAuthorization is what the server verified with one OAuth code. The user's token is not part of it.
type gitHubAuthorization struct {
	CodeHash string                       `json:"codeHash"`
	Accounts []githubapp.UserInstallation `json:"accounts"`
	More     bool                         `json:"more"`
}

func (s *GitHubServer) StartInstallation(
	ctx context.Context,
	req *githubv1.StartInstallationRequest,
) (*githubv1.StartInstallationResponse, error) {
	app, err := s.client()
	if err != nil {
		return nil, err
	}
	orgID, err := parseID("org_id", req.GetOrgId())
	if err != nil {
		return nil, err
	}
	p, err := requireSession(ctx)
	if err != nil {
		return nil, err
	}
	if err = check(ctx, s.authz, p, actions.New(actions.ConnectGitHub, orgID)); err != nil {
		return nil, err
	}
	state := bearer.New("")
	data, err := json.Marshal(pendingInstallation{OrgID: orgID, StateHash: bearer.Hash(state)})
	if err != nil {
		return nil, fmt.Errorf("encode GitHub connection: %w", err)
	}
	// Set, unlike a sign-in's Start, keeps the entry out of the sign-in cap; one key per user bounds it.
	if err = s.state.Set(ctx, gitHubInstallKey(p.UserID), data, gitHubInstallTTL); err != nil {
		return nil, authStoreUnavailable(err)
	}
	return &githubv1.StartInstallationResponse{
		AuthorizeUrl: app.AuthorizeURL(state),
		ExpiresAt:    timestamppb.New(time.Now().Add(gitHubInstallTTL)),
	}, nil
}

func (s *GitHubServer) AuthorizeInstallation(
	ctx context.Context,
	req *githubv1.AuthorizeInstallationRequest,
) (*githubv1.AuthorizeInstallationResponse, error) {
	app, err := s.client()
	if err != nil {
		return nil, err
	}
	key, stored, pending, err := s.pendingInstallation(ctx, req.GetState())
	if err != nil {
		return nil, err
	}
	codeHash := bearer.Hash(req.GetCode())
	// GitHub takes a code once, so a reload of the page it returned to reads the stored answer.
	if pending.Authorized == nil || pending.Authorized.CodeHash != codeHash {
		if pending.Authorized, err = authorizeGitHub(ctx, app, req.GetCode(), codeHash); err != nil {
			return nil, err
		}
		data, encodeErr := json.Marshal(pending)
		if encodeErr != nil {
			return nil, fmt.Errorf("encode GitHub connection: %w", encodeErr)
		}
		err = s.state.Replace(ctx, key, stored, data, gitHubInstallTTL)
		if errors.Is(err, errAuthStateNotFound) {
			return nil, errGitHubInstallGone
		}
		if err != nil {
			return nil, authStoreUnavailable(err)
		}
	}
	connected, err := s.queries.ListGitHubInstallations(ctx, pending.OrgID)
	if err != nil {
		return nil, fmt.Errorf("list GitHub installations: %w", err)
	}
	accounts := make([]*githubv1.InstalledAccount, 0, len(pending.Authorized.Accounts))
	for _, account := range pending.Authorized.Accounts {
		accounts = append(accounts, &githubv1.InstalledAccount{
			InstallationId: account.ID, Login: account.AccountLogin, Status: installedAccountStatus(account, connected),
		})
	}
	return &githubv1.AuthorizeInstallationResponse{
		OrgId:        pending.OrgID.String(),
		Accounts:     accounts,
		MoreAccounts: pending.Authorized.More,
		InstallUrl:   app.InstallURL(req.GetState()),
		AuthorizeUrl: app.AuthorizeURL(req.GetState()),
	}, nil
}

func authorizeGitHub(ctx context.Context, app *githubapp.App, code, codeHash string) (*gitHubAuthorization, error) {
	accounts, more, err := app.UserInstallations(ctx, code)
	if errors.Is(err, githubapp.ErrBadCode) {
		return nil, errGitHubInstallGone
	}
	if err != nil {
		return nil, gitHubCallError(err)
	}
	return &gitHubAuthorization{CodeHash: codeHash, Accounts: accounts, More: more}, nil
}

func installedAccountStatus(
	account githubapp.UserInstallation,
	connected []genDb.GithubInstallation,
) githubv1.InstalledAccountStatus {
	if slices.ContainsFunc(connected, func(row genDb.GithubInstallation) bool { return row.ID == account.ID }) {
		return githubv1.InstalledAccountStatus_INSTALLED_ACCOUNT_STATUS_CONNECTED
	}
	switch account.Role {
	case githubapp.RoleAdmin:
		return githubv1.InstalledAccountStatus_INSTALLED_ACCOUNT_STATUS_AVAILABLE
	case githubapp.RoleUnknown:
		return githubv1.InstalledAccountStatus_INSTALLED_ACCOUNT_STATUS_ROLE_UNKNOWN
	case githubapp.RoleOther:
		return githubv1.InstalledAccountStatus_INSTALLED_ACCOUNT_STATUS_NOT_ADMIN
	}
	return githubv1.InstalledAccountStatus_INSTALLED_ACCOUNT_STATUS_UNSPECIFIED
}

func (s *GitHubServer) CompleteInstallation(
	ctx context.Context,
	req *githubv1.CompleteInstallationRequest,
) (*githubv1.CompleteInstallationResponse, error) {
	if _, err := s.client(); err != nil {
		return nil, err
	}
	key, stored, pending, err := s.pendingInstallation(ctx, req.GetState())
	if err != nil {
		return nil, err
	}
	installation, verified := pending.verified(req.GetInstallationId())
	if !verified {
		return nil, errGitHubNotAdmin
	}
	taken, err := s.take(ctx, key, stored)
	if err != nil {
		return nil, err
	}
	linked, err := s.link(ctx, pending.OrgID, installation)
	if err != nil {
		return nil, s.restore(ctx, key, taken, err)
	}
	return &githubv1.CompleteInstallationResponse{
		OrgId: pending.OrgID.String(), Installation: installationProto(linked),
	}, nil
}

// verified returns the installation with this ID when GitHub answered that the user administers its account.
func (p pendingInstallation) verified(id int64) (githubapp.Installation, bool) {
	if p.Authorized == nil {
		return githubapp.Installation{}, false
	}
	for _, account := range p.Authorized.Accounts {
		if account.ID == id && account.Role == githubapp.RoleAdmin {
			return account.Installation, true
		}
	}
	return githubapp.Installation{}, false
}

// pendingInstallation returns the caller's connection that state names, with its key and stored
// value, after checking that the caller may still connect accounts to its organization.
func (s *GitHubServer) pendingInstallation(
	ctx context.Context,
	state string,
) (string, []byte, pendingInstallation, error) {
	p, err := requireSession(ctx)
	if err != nil {
		return "", nil, pendingInstallation{}, err
	}
	key := gitHubInstallKey(p.UserID)
	stored, err := s.state.Get(ctx, key)
	if errors.Is(err, errAuthStateNotFound) {
		return "", nil, pendingInstallation{}, errGitHubInstallGone
	}
	if err != nil {
		return "", nil, pendingInstallation{}, authStoreUnavailable(err)
	}
	pending, err := decodePendingInstallation(stored, state)
	if err != nil {
		return "", nil, pendingInstallation{}, err
	}
	if err = check(ctx, s.authz, p, actions.New(actions.ConnectGitHub, pending.OrgID)); err != nil {
		return "", nil, pendingInstallation{}, err
	}
	return key, stored, pending, nil
}

// take removes the connection while it is still the one the caller read. One that another tab
// started or authorized since stays, and the caller's is gone.
func (s *GitHubServer) take(ctx context.Context, key string, read []byte) (authEntry, error) {
	taken, err := s.state.Take(ctx, key)
	if errors.Is(err, errAuthStateNotFound) {
		return authEntry{}, errGitHubInstallGone
	}
	if err != nil {
		return authEntry{}, authStoreUnavailable(err)
	}
	if !bytes.Equal(taken.value, read) {
		return authEntry{}, s.restore(ctx, key, taken, errGitHubInstallGone)
	}
	return taken, nil
}

// restore puts a taken connection back for a retry and returns cause, or the store's error.
func (s *GitHubServer) restore(ctx context.Context, key string, taken authEntry, cause error) error {
	if err := s.state.Restore(ctx, key, taken); err != nil {
		return authStoreUnavailable(err)
	}
	return cause
}

func decodePendingInstallation(data []byte, state string) (pendingInstallation, error) {
	var pending pendingInstallation
	if err := json.Unmarshal(data, &pending); err != nil {
		return pendingInstallation{}, fmt.Errorf("decode GitHub connection: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(pending.StateHash), []byte(bearer.Hash(state))) != 1 {
		return pendingInstallation{}, errGitHubInstallGone
	}
	return pending, nil
}

// link connects the organization to the installation, beside any other organization connected to
// it. A reinstall on an account the organization already connected replaces its older connection,
// and its saved sources follow.
func (s *GitHubServer) link(
	ctx context.Context,
	orgID uuid.UUID,
	installation githubapp.Installation,
) (genDb.GithubInstallation, error) {
	var linked genDb.GithubInstallation
	err := withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		var linkErr error
		linked, linkErr = qtx.ReplaceGitHubInstallation(ctx, genDb.ReplaceGitHubInstallationParams{
			ID: installation.ID, OrgID: orgID, AccountLogin: installation.AccountLogin,
		})
		if errors.Is(linkErr, pgx.ErrNoRows) {
			linked, linkErr = qtx.LinkGitHubInstallation(ctx, genDb.LinkGitHubInstallationParams{
				ID: installation.ID, OrgID: orgID, AccountLogin: installation.AccountLogin,
			})
		}
		if linkErr != nil {
			return fmt.Errorf("link GitHub installation: %w", linkErr)
		}
		return audit.Record(ctx, qtx, audit.Action{
			Name:   audit.OrgUpdated,
			OrgID:  new(orgID),
			Target: audit.Target{Type: events.SubjectOrg, ID: new(orgID)},
			Data: map[string]any{
				"githubInstallationId": installation.ID, "githubAccount": installation.AccountLogin,
			},
		})
	})
	return linked, err
}

func (s *GitHubServer) ListInstallations(
	ctx context.Context,
	req *githubv1.ListInstallationsRequest,
) (*githubv1.ListInstallationsResponse, error) {
	orgID, err := parseID("org_id", req.GetOrgId())
	if err != nil {
		return nil, err
	}
	if err = authorize(ctx, s.authz, actions.ListGitHubInstallations, orgID); err != nil {
		return nil, err
	}
	rows, err := s.queries.ListGitHubInstallations(ctx, orgID)
	if err != nil {
		return nil, fmt.Errorf("list GitHub installations: %w", err)
	}
	out := make([]*githubv1.Installation, 0, len(rows))
	for _, row := range rows {
		out = append(out, installationProto(row))
	}
	return &githubv1.ListInstallationsResponse{Installations: out, Configured: s.app != nil}, nil
}

func (s *GitHubServer) ListInstallationSources(
	ctx context.Context,
	req *githubv1.ListInstallationSourcesRequest,
) (*githubv1.ListInstallationSourcesResponse, error) {
	orgID, err := parseID("org_id", req.GetOrgId())
	if err != nil {
		return nil, err
	}
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	if err = check(ctx, s.authz, p, actions.New(actions.ConnectGitHub, orgID)); err != nil {
		return nil, err
	}
	allWorkspaces, workspaceIDs, err := s.authz.ReadableWorkspaces(ctx, p.Scopes, orgID)
	if err != nil {
		return nil, err
	}
	resourceIDs, err := readableResources(ctx, s.authz, p, grantedResourceIDs(p.Scopes))
	if err != nil {
		return nil, err
	}
	rows, err := s.queries.ListGitHubInstallationSources(ctx, genDb.ListGitHubInstallationSourcesParams{
		OrgID: orgID, InstallationID: req.GetInstallationId(), AllWorkspaces: allWorkspaces,
		WorkspaceIds: workspaceIDs, ResourceIds: resourceIDs, RowLimit: maxInstallationSources,
	})
	if err != nil {
		return nil, fmt.Errorf("list the sources of a GitHub installation: %w", err)
	}
	total, err := s.queries.CountGitHubInstallationSources(ctx, genDb.CountGitHubInstallationSourcesParams{
		OrgID: orgID, InstallationID: req.GetInstallationId(),
	})
	if err != nil {
		return nil, fmt.Errorf("count the sources of a GitHub installation: %w", err)
	}
	out := make([]*githubv1.InstallationSource, 0, len(rows))
	for _, row := range rows {
		resourceType, typeErr := resourceTypeProto(string(row.ResourceType))
		if typeErr != nil {
			return nil, typeErr
		}
		out = append(out, &githubv1.InstallationSource{
			ResourceId: row.ResourceID.String(), ResourceName: row.ResourceName, ResourceType: resourceType,
			WorkspaceName: row.WorkspaceName, EnvironmentId: row.EnvironmentID.String(),
			EnvironmentName: row.EnvironmentName, Repository: row.Repository,
		})
	}
	return &githubv1.ListInstallationSourcesResponse{Sources: out, TotalCount: int32(total)}, nil
}

// DisconnectInstallation needs no GitHub App: it only changes what Loco saved.
func (s *GitHubServer) DisconnectInstallation(
	ctx context.Context,
	req *githubv1.DisconnectInstallationRequest,
) (*githubv1.DisconnectInstallationResponse, error) {
	orgID, err := parseID("org_id", req.GetOrgId())
	if err != nil {
		return nil, err
	}
	if err = authorize(ctx, s.authz, actions.ConnectGitHub, orgID); err != nil {
		return nil, err
	}
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		// A source saved at the same time waits for this lock, then finds the connection gone.
		connection, txErr := qtx.LockGitHubInstallation(ctx, genDb.LockGitHubInstallationParams{
			ID: req.GetInstallationId(), OrgID: orgID,
		})
		if errors.Is(txErr, pgx.ErrNoRows) {
			return errGitHubInstallationNotFound
		}
		if txErr != nil {
			return fmt.Errorf("lock GitHub installation: %w", txErr)
		}
		removed, txErr := qtx.DeleteGitHubInstallationSources(ctx, genDb.DeleteGitHubInstallationSourcesParams{
			OrgID: orgID, InstallationID: connection.ID,
		})
		if txErr != nil {
			return fmt.Errorf("delete the sources of a GitHub installation: %w", txErr)
		}
		for _, row := range removed {
			before := sourceProto(genDb.GithubSource{
				Repository: row.Repository, Branch: row.Branch, Folder: row.Folder,
				DockerfilePath: row.DockerfilePath, AutoDeploy: row.AutoDeploy,
			})
			resource := genDb.Resource{ID: row.ResourceID, WorkspaceID: row.WorkspaceID}
			key := genDb.GetGitHubSourceParams{ResourceID: row.ResourceID, EnvironmentID: row.EnvironmentID}
			if txErr = recordSourceChange(ctx, qtx, resource, key, before, nil); txErr != nil {
				return txErr
			}
		}
		if txErr = qtx.DeleteGitHubInstallation(ctx, genDb.DeleteGitHubInstallationParams{
			ID: connection.ID, OrgID: orgID,
		}); txErr != nil {
			return fmt.Errorf("delete GitHub installation: %w", txErr)
		}
		return audit.Record(ctx, qtx, audit.Action{
			Name:    audit.OrgUpdated,
			OrgID:   new(orgID),
			Target:  audit.Target{Type: events.SubjectOrg, ID: new(orgID)},
			Changes: map[string]audit.Change{"githubAccount": {Before: connection.AccountLogin}},
			Data:    map[string]any{"githubInstallationId": connection.ID},
		})
	})
	if err != nil {
		return nil, err
	}
	return &githubv1.DisconnectInstallationResponse{}, nil
}

func (s *GitHubServer) ListRepositories(
	ctx context.Context,
	req *githubv1.ListRepositoriesRequest,
) (*githubv1.ListRepositoriesResponse, error) {
	app, err := s.client()
	if err != nil {
		return nil, err
	}
	orgID, err := s.workspaceOrg(ctx, req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	page, err := gitHubPage(req.GetPageToken())
	if err != nil {
		return nil, err
	}
	_, err = s.queries.GetGitHubInstallation(ctx, genDb.GetGitHubInstallationParams{
		ID: req.GetInstallationId(), OrgID: orgID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errGitHubInstallationNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get GitHub installation: %w", err)
	}
	repos, more, err := app.Repositories(ctx, req.GetInstallationId(), page)
	if err != nil {
		return nil, gitHubCallError(err)
	}
	out := make([]*githubv1.Repository, 0, len(repos))
	for _, repo := range repos {
		out = append(out, repositoryProto(repo, req.GetInstallationId()))
	}
	return &githubv1.ListRepositoriesResponse{Repositories: out, NextPageToken: nextGitHubPage(page, more)}, nil
}

func (s *GitHubServer) ListBranches(
	ctx context.Context,
	req *githubv1.ListBranchesRequest,
) (*githubv1.ListBranchesResponse, error) {
	orgID, err := s.workspaceOrg(ctx, req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	page, err := gitHubPage(req.GetPageToken())
	if err != nil {
		return nil, err
	}
	installationID, repo, err := resolveRepository(ctx, s.queries, s.app, orgID, req.GetRepository())
	if err != nil {
		return nil, err
	}
	branches, more, err := s.app.Branches(ctx, installationID, repo.FullName, page)
	if err != nil {
		return nil, gitHubCallError(err)
	}
	return &githubv1.ListBranchesResponse{Branches: branches, NextPageToken: nextGitHubPage(page, more)}, nil
}

func (s *GitHubServer) ResolveRepository(
	ctx context.Context,
	req *githubv1.ResolveRepositoryRequest,
) (*githubv1.ResolveRepositoryResponse, error) {
	orgID, err := s.workspaceOrg(ctx, req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	installationID, repo, err := resolveRepository(ctx, s.queries, s.app, orgID, req.GetRepository())
	if err != nil {
		return nil, err
	}
	return &githubv1.ResolveRepositoryResponse{Repository: repositoryProto(repo, installationID)}, nil
}

func (s *GitHubServer) GetExposedPort(
	ctx context.Context,
	req *githubv1.GetExposedPortRequest,
) (*githubv1.GetExposedPortResponse, error) {
	orgID, err := s.workspaceOrg(ctx, req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	installationID, repo, err := resolveRepository(ctx, s.queries, s.app, orgID, req.GetRepository())
	if err != nil {
		return nil, err
	}
	file := path.Join(req.GetFolder(), dockerfileOrDefault(req.GetDockerfilePath()))
	dockerfile, err := s.app.File(ctx, installationID, repo.FullName, file, req.GetBranch())
	if githubapp.NotFound(err) {
		return &githubv1.GetExposedPortResponse{}, nil
	}
	if githubapp.Permanent(err) {
		return nil, connect.NewError(connect.CodeFailedPrecondition, "Loco cannot read "+file).WithCause(err)
	}
	if err != nil {
		return nil, gitHubCallError(err)
	}
	return &githubv1.GetExposedPortResponse{Port: exposedport.FromDockerfile(string(dockerfile))}, nil
}

func (s *GitHubServer) GetSource(
	ctx context.Context,
	req *githubv1.GetSourceRequest,
) (*githubv1.GetSourceResponse, error) {
	key, err := s.sourceKey(ctx, actions.GetResource, req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	config, err := resourceEnvironment(ctx, s.queries, key.ResourceID, key.EnvironmentID)
	if err != nil {
		return nil, err
	}
	source, err := s.queries.GetGitHubSource(ctx, key)
	if errors.Is(err, pgx.ErrNoRows) {
		return &githubv1.GetSourceResponse{Revision: config.Revision}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get GitHub source: %w", err)
	}
	return &githubv1.GetSourceResponse{Source: sourceProto(source), Revision: config.Revision}, nil
}

func (s *GitHubServer) SetSource(
	ctx context.Context,
	req *githubv1.SetSourceRequest,
) (*githubv1.SetSourceResponse, error) {
	key, err := s.sourceKey(ctx, actions.UpdateResource, req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	resource, err := s.unmanagedResource(ctx, key.ResourceID)
	if err != nil {
		return nil, err
	}
	orgID, err := s.queries.GetOrganizationIDByWorkspaceID(ctx, resource.WorkspaceID)
	if err != nil {
		return nil, fmt.Errorf("get workspace organization: %w", err)
	}
	installationID, repo, err := resolveRepository(ctx, s.queries, s.app, orgID, req.GetRepository())
	if err != nil {
		return nil, err
	}
	if _, err = s.app.Branch(ctx, installationID, repo.FullName, req.GetBranch()); err != nil {
		return nil, gitHubCallError(err)
	}
	folder := req.GetFolder()
	if folder == "" {
		folder = gitHubRootFolder
	}

	var saved genDb.GithubSource
	var revision int64
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		var txErr error
		revision, txErr = bumpRevisionIf(ctx, qtx, key, req.GetRevision())
		if txErr != nil {
			return txErr
		}
		previous, txErr := gitHubSourceIfAny(ctx, qtx, key)
		if txErr != nil {
			return txErr
		}
		saved, txErr = saveSource(ctx, qtx, genDb.UpsertGitHubSourceParams{
			ResourceID:     key.ResourceID,
			EnvironmentID:  key.EnvironmentID,
			InstallationID: installationID,
			Repository:     repo.FullName,
			Branch:         req.GetBranch(),
			Folder:         folder,
			DockerfilePath: req.DockerfilePath,
			AutoDeploy:     req.AutoDeploy,
		})
		if txErr != nil {
			return txErr
		}
		return recordSourceChange(ctx, qtx, resource, key, previous, sourceProto(saved))
	})
	if err != nil {
		return nil, err
	}
	return &githubv1.SetSourceResponse{Source: sourceProto(saved), Revision: revision}, nil
}

func (s *GitHubServer) DeleteSource(
	ctx context.Context,
	req *githubv1.DeleteSourceRequest,
) (*githubv1.DeleteSourceResponse, error) {
	key, err := s.sourceKey(ctx, actions.UpdateResource, req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	resource, err := s.unmanagedResource(ctx, key.ResourceID)
	if err != nil {
		return nil, err
	}
	var revision int64
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		previous, txErr := gitHubSourceIfAny(ctx, qtx, key)
		if txErr != nil {
			return txErr
		}
		if previous == nil {
			config, configErr := resourceEnvironment(ctx, qtx, key.ResourceID, key.EnvironmentID)
			revision = config.Revision
			return configErr
		}
		revision, txErr = bumpRevisionIf(ctx, qtx, key, req.GetRevision())
		if txErr != nil {
			return txErr
		}
		if _, txErr = qtx.DeleteGitHubSource(ctx, genDb.DeleteGitHubSourceParams(key)); txErr != nil {
			return fmt.Errorf("delete GitHub source: %w", txErr)
		}
		return recordSourceChange(ctx, qtx, resource, key, previous, nil)
	})
	if err != nil {
		return nil, err
	}
	return &githubv1.DeleteSourceResponse{Revision: revision}, nil
}

// unmanagedResource returns the resource unless a loco.yaml partial owns it, whose file holds its source.
func (s *GitHubServer) unmanagedResource(ctx context.Context, resourceID uuid.UUID) (genDb.Resource, error) {
	resource, err := s.queries.GetResourceByID(ctx, resourceID)
	if err != nil {
		return genDb.Resource{}, fmt.Errorf("get resource: %w", err)
	}
	if resource.Partial != nil {
		return genDb.Resource{}, errManagedGitHubSource.Detail("partial %s", *resource.Partial)
	}
	return resource, nil
}

// workspaceOrg authorizes reading the workspace's repositories and returns its organization.
func (s *GitHubServer) workspaceOrg(ctx context.Context, rawWorkspaceID string) (uuid.UUID, error) {
	workspaceID, err := parseID("workspace_id", rawWorkspaceID)
	if err != nil {
		return uuid.Nil, err
	}
	if err = authorize(ctx, s.authz, actions.ReadGitHubRepositories, workspaceID); err != nil {
		return uuid.Nil, err
	}
	orgID, err := s.queries.GetOrganizationIDByWorkspaceID(ctx, workspaceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrWorkspaceNotFound
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("get workspace organization: %w", err)
	}
	return orgID, nil
}

// resolveRepository finds the repository through the organization's installation on its owner.
func resolveRepository(
	ctx context.Context,
	queries genDb.Querier,
	app *githubapp.App,
	orgID uuid.UUID,
	text string,
) (int64, githubapp.Repository, error) {
	if app == nil {
		return 0, githubapp.Repository{}, gitHubUnavailable()
	}
	owner, name, err := githubapp.ParseRepository(text)
	if err != nil {
		return 0, githubapp.Repository{}, rpcerr.New(connect.CodeInvalidArgument, err)
	}
	installationID, err := queries.GetGitHubInstallationForAccount(ctx, genDb.GetGitHubInstallationForAccountParams{
		OrgID: orgID, AccountLogin: owner,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, githubapp.Repository{}, installationRequired(
			fmt.Errorf("the organization is not connected to the GitHub account %s", owner),
		)
	}
	if err != nil {
		return 0, githubapp.Repository{}, fmt.Errorf("get GitHub installation: %w", err)
	}
	repo, err := app.Repository(ctx, installationID, owner+"/"+name)
	if gitHubErr, ok := errors.AsType[*githubapp.Error](err); ok && gitHubErr.Status == http.StatusNotFound {
		return 0, githubapp.Repository{}, installationRequired(
			fmt.Errorf("the GitHub App installed on %s cannot access %s/%s", owner, owner, name),
		)
	}
	if err != nil {
		return 0, githubapp.Repository{}, gitHubCallError(err)
	}
	return installationID, repo, nil
}

func (s *GitHubServer) sourceKey(
	ctx context.Context,
	action actions.Action,
	rawResourceID, rawEnvironmentID string,
) (genDb.GetGitHubSourceParams, error) {
	resourceID, err := parseID("resource_id", rawResourceID)
	if err != nil {
		return genDb.GetGitHubSourceParams{}, err
	}
	environmentID, err := parseID("environment_id", rawEnvironmentID)
	if err != nil {
		return genDb.GetGitHubSourceParams{}, err
	}
	if err = authorize(ctx, s.authz, action, resourceID); err != nil {
		return genDb.GetGitHubSourceParams{}, err
	}
	return genDb.GetGitHubSourceParams{ResourceID: resourceID, EnvironmentID: environmentID}, nil
}

// bumpRevisionIf moves the resource environment's revision on when it is still the one the caller loaded.
func bumpRevisionIf(
	ctx context.Context,
	qtx *genDb.Queries,
	key genDb.GetGitHubSourceParams,
	loaded int64,
) (int64, error) {
	revision, err := qtx.BumpResourceEnvironmentRevisionIf(ctx, genDb.BumpResourceEnvironmentRevisionIfParams{
		ResourceID: key.ResourceID, EnvironmentID: key.EnvironmentID, Revision: loaded,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		if _, configErr := resourceEnvironment(ctx, qtx, key.ResourceID, key.EnvironmentID); configErr != nil {
			return 0, configErr
		}
		return 0, errResourceRevisionMoved
	}
	if err != nil {
		return 0, fmt.Errorf("bump resource environment revision: %w", err)
	}
	return revision, nil
}

func gitHubSourceIfAny(
	ctx context.Context,
	qtx *genDb.Queries,
	key genDb.GetGitHubSourceParams,
) (*githubv1.Source, error) {
	source, err := qtx.GetGitHubSource(ctx, key)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get GitHub source: %w", err)
	}
	return sourceProto(source), nil
}

// saveSource saves the source, or fails with InstallationRequired when the organization
// disconnected the installation after the caller resolved the repository through it.
func saveSource(
	ctx context.Context,
	qtx *genDb.Queries,
	params genDb.UpsertGitHubSourceParams,
) (genDb.GithubSource, error) {
	saved, err := qtx.UpsertGitHubSource(ctx, params)
	if pgForeignKeyConstraint(err) == pgSourceConnectionReference {
		return genDb.GithubSource{}, installationRequired(
			fmt.Errorf("the organization disconnected the GitHub account of %s", params.Repository),
		)
	}
	if err != nil {
		return genDb.GithubSource{}, fmt.Errorf("save GitHub source: %w", err)
	}
	return saved, nil
}

func recordSourceChange(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	key genDb.GetGitHubSourceParams,
	before, after *githubv1.Source,
) error {
	return audit.Record(ctx, qtx, audit.Action{
		Name:          audit.ResourceUpdated,
		EnvironmentID: new(key.EnvironmentID),
		WorkspaceID:   new(resource.WorkspaceID),
		Target:        audit.Target{Type: events.SubjectResource, ID: new(resource.ID)},
		Changes:       map[string]audit.Change{"githubSource": {Before: before, After: after}},
	})
}

// client is the app, or a GitHubUnavailable error on a server without one.
func (s *GitHubServer) client() (*githubapp.App, error) {
	if s.app == nil {
		return nil, gitHubUnavailable()
	}
	return s.app, nil
}

func gitHubUnavailable() error {
	return withDetail(rpcerr.New(connect.CodeFailedPrecondition, errGitHubNotConfigured), &githubv1.GitHubUnavailable{})
}

func installationRequired(err error) error {
	return withDetail(rpcerr.New(connect.CodeFailedPrecondition, err), &githubv1.InstallationRequired{})
}

// gitHubCallError passes on the message GitHub answered with, such as a suspended installation's.
func gitHubCallError(err error) error {
	gitHubErr, ok := errors.AsType[*githubapp.Error](err)
	if !ok {
		return fmt.Errorf("call GitHub: %w", err)
	}
	code := connect.CodeFailedPrecondition
	if gitHubErr.Status == http.StatusNotFound {
		code = connect.CodeNotFound
	}
	return connect.NewError(code, "GitHub: "+gitHubErr.Message).WithCause(err)
}

func gitHubInstallKey(userID uuid.UUID) string {
	return "github:install:" + userID.String()
}

func gitHubPage(token string) (int, error) {
	if token == "" {
		return 1, nil
	}
	page, err := strconv.Atoi(token)
	if err != nil || page < 1 {
		return 0, errGitHubPageToken
	}
	return page, nil
}

func nextGitHubPage(page int, more bool) string {
	if !more {
		return ""
	}
	return strconv.Itoa(page + 1)
}

func installationProto(row genDb.GithubInstallation) *githubv1.Installation {
	return &githubv1.Installation{Id: row.ID, AccountLogin: row.AccountLogin, CreatedAt: timestamppb.New(row.CreatedAt)}
}

func repositoryProto(repo githubapp.Repository, installationID int64) *githubv1.Repository {
	return &githubv1.Repository{
		FullName:       repo.FullName,
		DefaultBranch:  repo.DefaultBranch,
		Private:        repo.Private,
		InstallationId: installationID,
	}
}

func sourceProto(row genDb.GithubSource) *githubv1.Source {
	return &githubv1.Source{
		Repository: row.Repository, Branch: row.Branch, Folder: row.Folder, DockerfilePath: row.DockerfilePath,
		AutoDeploy: row.AutoDeploy,
	}
}

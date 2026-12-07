package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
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
	"github.com/team-loco/loco/api/pkg/githubapp"
	githubv1 "github.com/team-loco/loco/gen/go/loco/github/v1"
	"github.com/team-loco/loco/internal/bearer"
	"github.com/team-loco/loco/internal/rpcerr"
)

const (
	// gitHubInstallTTL is how long a started connection waits for GitHub's redirect.
	gitHubInstallTTL = 10 * time.Minute
	gitHubRootFolder = "."
)

var (
	errGitHubNotConfigured = errors.New("GitHub is not configured on this server")
	errGitHubInstallGone   = rpcerr.NewCoded(
		connect.CodeFailedPrecondition, "the GitHub connection expired or was already completed; start it again",
	)
	errGitHubInstallOtherUser = rpcerr.NewCoded(
		connect.CodePermissionDenied, "another user started this GitHub connection",
	)
	errGitHubInstallOwned = rpcerr.NewCoded(
		connect.CodeAlreadyExists, "this GitHub installation is connected to another organization",
	)
	errGitHubInstallationNotFound = rpcerr.NewCoded(connect.CodeNotFound, "GitHub installation not found")
	errGitHubPageToken            = rpcerr.NewCoded(connect.CodeInvalidArgument, "invalid page_token")
)

// GitHubServer connects organizations to the GitHub App and saves the repositories services build from.
type GitHubServer struct {
	db      *pgxpool.Pool
	queries genDb.Querier
	authz   *authz.Authorizer
	// app is nil when the server has no GitHub App.
	app   *githubapp.App
	state authStore
	now   func() time.Time
}

func NewGitHubServer(db *pgxpool.Pool, queries genDb.Querier, app *githubapp.App) *GitHubServer {
	return &GitHubServer{
		db:      db,
		queries: queries,
		authz:   authz.New(queries),
		app:     app,
		state:   pgAuthStore{pool: db, queries: queries, maxSignIns: maxAuthStates},
		now:     time.Now,
	}
}

// pendingInstallation is what a started connection stores under its state.
type pendingInstallation struct {
	OrgID  uuid.UUID `json:"orgId"`
	UserID uuid.UUID `json:"userId"`
}

func (s *GitHubServer) StartInstallation(
	ctx context.Context,
	req *githubv1.StartInstallationRequest,
) (*githubv1.StartInstallationResponse, error) {
	if s.app == nil {
		return nil, gitHubUnavailable()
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
	data, err := json.Marshal(pendingInstallation{OrgID: orgID, UserID: p.UserID})
	if err != nil {
		return nil, fmt.Errorf("encode GitHub connection: %w", err)
	}
	if err = s.state.Start(ctx, gitHubInstallTTL, startEntry{key: gitHubInstallKey(state), value: data}); err != nil {
		return nil, authStoreUnavailable(err)
	}
	return &githubv1.StartInstallationResponse{
		InstallUrl:   s.app.InstallURL(state),
		AuthorizeUrl: s.app.AuthorizeURL(state),
		ExpiresAt:    timestamppb.New(s.now().Add(gitHubInstallTTL)),
	}, nil
}

func (s *GitHubServer) CompleteInstallation(
	ctx context.Context,
	req *githubv1.CompleteInstallationRequest,
) (*githubv1.CompleteInstallationResponse, error) {
	if s.app == nil {
		return nil, gitHubUnavailable()
	}
	p, err := requireSession(ctx)
	if err != nil {
		return nil, err
	}
	taken, err := s.state.Take(ctx, gitHubInstallKey(req.GetState()))
	if errors.Is(err, errAuthStateNotFound) {
		return nil, errGitHubInstallGone
	}
	if err != nil {
		return nil, authStoreUnavailable(err)
	}
	var pending pendingInstallation
	if err = json.Unmarshal(taken.value, &pending); err != nil {
		return nil, fmt.Errorf("decode GitHub connection: %w", err)
	}
	if pending.UserID != p.UserID {
		return nil, errGitHubInstallOtherUser
	}
	if err = check(ctx, s.authz, p, actions.New(actions.ConnectGitHub, pending.OrgID)); err != nil {
		return nil, err
	}
	installation, err := s.app.AuthorizeInstallation(ctx, req.GetCode(), req.GetInstallationId())
	if errors.Is(err, githubapp.ErrNoAccess) {
		return nil, rpcerr.New(connect.CodePermissionDenied, err)
	}
	if err != nil {
		return nil, gitHubCallError(err)
	}

	var linked genDb.GithubInstallation
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		var linkErr error
		linked, linkErr = qtx.LinkGitHubInstallation(ctx, genDb.LinkGitHubInstallationParams{
			ID: installation.ID, OrgID: pending.OrgID, AccountLogin: installation.AccountLogin,
		})
		if errors.Is(linkErr, pgx.ErrNoRows) {
			return errGitHubInstallOwned
		}
		if linkErr != nil {
			return fmt.Errorf("link GitHub installation: %w", linkErr)
		}
		return audit.Record(ctx, qtx, audit.Action{
			Name:   audit.OrgUpdated,
			OrgID:  new(pending.OrgID),
			Target: audit.Target{Type: events.SubjectOrg, ID: new(pending.OrgID)},
			Data: map[string]any{
				"githubInstallationId": installation.ID, "githubAccount": installation.AccountLogin,
			},
		})
	})
	if err != nil {
		return nil, err
	}
	return &githubv1.CompleteInstallationResponse{
		OrgId: pending.OrgID.String(), Installation: installationProto(linked),
	}, nil
}

func (s *GitHubServer) ListInstallations(
	ctx context.Context,
	req *githubv1.ListInstallationsRequest,
) (*githubv1.ListInstallationsResponse, error) {
	if s.app == nil {
		return nil, gitHubUnavailable()
	}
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
	return &githubv1.ListInstallationsResponse{Installations: out}, nil
}

func (s *GitHubServer) ListRepositories(
	ctx context.Context,
	req *githubv1.ListRepositoriesRequest,
) (*githubv1.ListRepositoriesResponse, error) {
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
	repos, more, err := s.app.Repositories(ctx, req.GetInstallationId(), page)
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
	installationID, repo, err := s.resolveRepository(ctx, orgID, req.GetRepository())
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
	installationID, repo, err := s.resolveRepository(ctx, orgID, req.GetRepository())
	if err != nil {
		return nil, err
	}
	return &githubv1.ResolveRepositoryResponse{Repository: repositoryProto(repo, installationID)}, nil
}

func (s *GitHubServer) GetSource(
	ctx context.Context,
	req *githubv1.GetSourceRequest,
) (*githubv1.GetSourceResponse, error) {
	if s.app == nil {
		return nil, gitHubUnavailable()
	}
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
	if s.app == nil {
		return nil, gitHubUnavailable()
	}
	key, err := s.sourceKey(ctx, actions.UpdateResource, req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	resource, err := s.queries.GetResourceByID(ctx, key.ResourceID)
	if err != nil {
		return nil, fmt.Errorf("get resource: %w", err)
	}
	orgID, err := s.queries.GetOrganizationIDByWorkspaceID(ctx, resource.WorkspaceID)
	if err != nil {
		return nil, fmt.Errorf("get workspace organization: %w", err)
	}
	installationID, repo, err := s.resolveRepository(ctx, orgID, req.GetRepository())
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
		saved, txErr = qtx.UpsertGitHubSource(ctx, genDb.UpsertGitHubSourceParams{
			ResourceID:     key.ResourceID,
			EnvironmentID:  key.EnvironmentID,
			InstallationID: installationID,
			Repository:     repo.FullName,
			Branch:         req.GetBranch(),
			Folder:         folder,
			DockerfilePath: req.DockerfilePath,
		})
		if txErr != nil {
			return fmt.Errorf("save GitHub source: %w", txErr)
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
	if s.app == nil {
		return nil, gitHubUnavailable()
	}
	key, err := s.sourceKey(ctx, actions.UpdateResource, req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	resource, err := s.queries.GetResourceByID(ctx, key.ResourceID)
	if err != nil {
		return nil, fmt.Errorf("get resource: %w", err)
	}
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

// workspaceOrg authorizes reading the workspace's repositories and returns its organization.
func (s *GitHubServer) workspaceOrg(ctx context.Context, rawWorkspaceID string) (uuid.UUID, error) {
	if s.app == nil {
		return uuid.Nil, gitHubUnavailable()
	}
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
func (s *GitHubServer) resolveRepository(
	ctx context.Context,
	orgID uuid.UUID,
	text string,
) (int64, githubapp.Repository, error) {
	owner, name, err := githubapp.ParseRepository(text)
	if err != nil {
		return 0, githubapp.Repository{}, rpcerr.New(connect.CodeInvalidArgument, err)
	}
	installations, err := s.queries.ListGitHubInstallations(ctx, orgID)
	if err != nil {
		return 0, githubapp.Repository{}, fmt.Errorf("list GitHub installations: %w", err)
	}
	index := slices.IndexFunc(installations, func(i genDb.GithubInstallation) bool {
		return strings.EqualFold(i.AccountLogin, owner)
	})
	if index < 0 {
		return 0, githubapp.Repository{}, installationRequired(
			fmt.Errorf("the organization has not installed the GitHub App on %s", owner),
		)
	}
	installationID := installations[index].ID
	repo, err := s.app.Repository(ctx, installationID, owner+"/"+name)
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

func gitHubInstallKey(state string) string {
	return "github:install:" + bearer.Hash(state)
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
	}
}

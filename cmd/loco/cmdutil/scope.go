package cmdutil

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/session"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
	"github.com/team-loco/loco/gen/go/loco/workspace/v1/workspacev1connect"
	"github.com/team-loco/loco/internal/rpc"
)

var (
	errOrgNotSpecified = errors.New(
		"org not specified and no default found. Use --org flag or set LOCO_ORG environment variable",
	)
	errWorkspaceNotSpecified = errors.New(
		"workspace not specified and no default found. Use --workspace flag or set LOCO_WORKSPACE environment variable",
	)
	errTokenWorkspaceID = errors.New("set --workspace or LOCO_WORKSPACE to the workspace ID when using LOCO_TOKEN")
	errNotFound         = errors.New("not found")
	errAmbiguousName    = errors.New("pass the ID")
)

// ResolveOrg resolves an organization ID or name from flag > env > config.
// The saved config scope yields the ID.
func ResolveOrg(cmd *cobra.Command, loadConfig func() (*session.SessionConfig, error)) (string, error) {
	org, err := cmd.Flags().GetString("org")
	if err != nil {
		return "", fmt.Errorf("error reading org flag: %w", err)
	}
	if org != "" {
		slog.Debug("using org from flag")
		return org, nil
	}

	org = os.Getenv("LOCO_ORG")
	if org != "" {
		slog.Debug("using org from environment variable")
		return org, nil
	}

	cfg, err := loadConfig()
	if err != nil {
		return "", fmt.Errorf("load config: %w", err)
	}

	if cfg.Organization.ID != "" {
		slog.Debug("using org from default config")
		return cfg.Organization.ID, nil
	}

	return "", errOrgNotSpecified
}

// AddOrgFlags adds the --org and --host flags ResolveOrgID reads.
func AddOrgFlags(cmd *cobra.Command) {
	cmd.Flags().String("host", "", "API host URL")
	cmd.Flags().String("org", "", "Organization name or ID (defaults to LOCO_ORG or the current scope)")
}

// ResolveOrgID returns the ID of the organization ResolveOrg names. An ID is returned as given, so
// an organization-owned API token, which has no user to list organizations for, can use it; only a
// name is looked up among the caller's organizations.
func ResolveOrgID(cmd *cobra.Command, clients *rpc.Clients) (string, error) {
	ref, err := ResolveOrg(cmd, session.Load)
	if err != nil {
		return "", err
	}
	if _, parseErr := uuid.Parse(ref); parseErr == nil {
		return ref, nil
	}
	org, err := FindUserOrg(cmd.Context(), clients, ref)
	if err != nil {
		return "", err
	}
	return org.GetId(), nil
}

// FindUserOrg returns the caller's organization whose ID or name is ref.
func FindUserOrg(ctx context.Context, clients *rpc.Clients, ref string) (*orgv1.Organization, error) {
	orgs, err := ListUserOrgs(ctx, clients.User, clients.Org)
	if err != nil {
		return nil, fmt.Errorf("unable to list organizations: %w", err)
	}
	return FindOrg(orgs, ref)
}

// ResolveWorkspace resolves a workspace ID or name from flag > env > config.
// The saved config scope yields the ID.
func ResolveWorkspace(cmd *cobra.Command, loadConfig func() (*session.SessionConfig, error)) (string, error) {
	workspace, err := cmd.Flags().GetString("workspace")
	if err != nil {
		return "", fmt.Errorf("error reading workspace flag: %w", err)
	}
	if workspace != "" {
		slog.Debug("using workspace from flag")
		return workspace, nil
	}

	workspace = os.Getenv("LOCO_WORKSPACE")
	if workspace != "" {
		slog.Debug("using workspace from environment variable")
		return workspace, nil
	}

	cfg, err := loadConfig()
	if err != nil {
		return "", fmt.Errorf("load config: %w", err)
	}

	if cfg.Workspace.ID != "" {
		slog.Debug("using workspace from default config")
		return cfg.Workspace.ID, nil
	}

	return "", errWorkspaceNotSpecified
}

// ResolveWorkspaceID resolves workspace ID, first checking config cache then API.
func ResolveWorkspaceID(
	ctx context.Context,
	cmd *cobra.Command,
	loadConfig func() (*session.SessionConfig, error),
	workspaceClient workspacev1connect.WorkspaceServiceClient,
) (string, error) {
	cfg, err := loadConfig()
	if err != nil {
		return "", fmt.Errorf("failed to load config: %w", err)
	}

	workspace, err := ResolveWorkspace(cmd, loadConfig)
	if err != nil {
		return "", err
	}

	org, err := ResolveOrg(cmd, loadConfig)
	if err != nil {
		return "", err
	}

	if org == cfg.Organization.ID && workspace == cfg.Workspace.ID {
		return cfg.Workspace.ID, nil
	}

	workspaces, err := ListUserWorkspaces(ctx, workspaceClient)
	if err != nil {
		return "", fmt.Errorf("failed to get workspaces: %w", err)
	}

	ws, err := FindWorkspace(workspaces, org, workspace)
	if err != nil {
		return "", err
	}
	return ws.GetId(), nil
}

func resolveTokenWorkspaceID(
	ctx context.Context,
	cmd *cobra.Command,
	client workspacev1connect.WorkspaceServiceClient,
) (string, error) {
	// Resolve an explicit workspace with workspace permissions. Scoped tokens
	// cannot use the user workspace list or rely on a saved login's selection.
	load := func() (*session.SessionConfig, error) { return &session.SessionConfig{}, nil }
	ref, err := ResolveWorkspace(cmd, load)
	if err != nil {
		if errors.Is(err, errWorkspaceNotSpecified) {
			return "", errTokenWorkspaceID
		}
		return "", err
	}
	id, err := uuid.Parse(ref)
	if err != nil {
		return "", errTokenWorkspaceID
	}
	org, err := ResolveOrg(cmd, load)
	if err != nil {
		return "", err
	}
	resp, err := client.GetWorkspace(ctx, &workspacev1.GetWorkspaceRequest{WorkspaceId: id.String()})
	if err != nil {
		return "", fmt.Errorf("get workspace: %w", err)
	}
	workspace := resp.GetWorkspace()
	if org != workspace.GetOrgId() && org != workspace.GetOrgName() {
		return "", fmt.Errorf("workspace %q in organization %q %w", ref, org, errNotFound)
	}
	return workspace.GetId(), nil
}

// FindOrg returns the organization whose ID or name is ref. Names are not
// unique, so a name shared by several organizations is an error.
func FindOrg(orgs []*orgv1.Organization, ref string) (*orgv1.Organization, error) {
	return findOne(orgs, ref, "organization", (*orgv1.Organization).GetId, (*orgv1.Organization).GetName)
}

// FindWorkspace returns the workspace whose ID or name is workspace, in the
// organization whose ID or name is org.
func FindWorkspace(workspaces []*workspacev1.Workspace, org, workspace string) (*workspacev1.Workspace, error) {
	var inOrg []*workspacev1.Workspace
	for _, ws := range workspaces {
		if ws.GetOrgId() == org || ws.GetOrgName() == org {
			inOrg = append(inOrg, ws)
		}
	}
	ws, err := findOne(inOrg, workspace, "workspace", (*workspacev1.Workspace).GetId, (*workspacev1.Workspace).GetName)
	if err != nil {
		return nil, fmt.Errorf("in organization %q: %w", org, err)
	}
	return ws, nil
}

func findOne[T any](items []T, ref, kind string, id, name func(T) string) (T, error) {
	var named []T
	for _, item := range items {
		if id(item) == ref {
			return item, nil
		}
		if name(item) == ref {
			named = append(named, item)
		}
	}
	var zero T
	switch len(named) {
	case 0:
		return zero, fmt.Errorf("%s %q %w", kind, ref, errNotFound)
	case 1:
		return named[0], nil
	default:
		return zero, fmt.Errorf("%s name %q matches %d %ss, %w", kind, ref, len(named), kind, errAmbiguousName)
	}
}

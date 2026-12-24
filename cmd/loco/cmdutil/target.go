package cmdutil

import (
	"context"
	"fmt"

	"connectrpc.com/connect/v2"
	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/auth"
	"github.com/team-loco/loco/cmd/internal/session"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// Target is the authenticated API connection plus the workspace and environment once resolved.
type Target struct {
	auth.Login
	WorkspaceID string
	Environment *environmentv1.Environment
}

// AddWorkspaceFlags adds the --org, --workspace and --host flags ResolveTarget reads.
func AddWorkspaceFlags(cmd *cobra.Command) {
	cmd.Flags().String("org", "", "Organization name")
	cmd.Flags().String("workspace", "", "Workspace name")
	cmd.Flags().String("host", "", "API host URL")
}

// AddEnvironmentFlag adds the --env flag WithEnvironment reads.
func AddEnvironmentFlag(cmd *cobra.Command) {
	cmd.Flags().String("env", "", "Environment name (defaults to the workspace's only environment)")
}

// ResolveLogin resolves the host and credentials, without a workspace.
func ResolveLogin(cmd *cobra.Command) (Target, error) {
	login, err := auth.ResolveLocoLogin(cmd)
	if err != nil {
		return Target{}, err
	}
	return Target{Login: login}, nil
}

// ResolveTarget resolves the host, credentials and workspace.
func ResolveTarget(ctx context.Context, cmd *cobra.Command) (Target, error) {
	t, err := ResolveLogin(cmd)
	if err != nil {
		return Target{}, err
	}
	return t.WithWorkspace(ctx, cmd)
}

// WithWorkspace resolves the workspace --workspace, LOCO_WORKSPACE or the saved scope selects.
func (t Target) WithWorkspace(ctx context.Context, cmd *cobra.Command) (Target, error) {
	var err error
	if t.APIToken {
		t.WorkspaceID, err = resolveTokenWorkspaceID(ctx, cmd, t.Clients.Workspace)
	} else {
		t.WorkspaceID, err = ResolveWorkspaceID(ctx, cmd, session.Load, t.Clients.Workspace)
	}
	if err != nil {
		return Target{}, err
	}
	return t, nil
}

// WithEnvironment resolves the workspace environment selected by --env or LOCO_ENV,
// asking in a terminal when interactive is set and several exist.
func (t Target) WithEnvironment(ctx context.Context, cmd *cobra.Command, interactive bool) (Target, error) {
	env, err := ResolveEnvironment(ctx, cmd, t.Clients.Environment, interactive, t.WorkspaceID)
	if err != nil {
		return Target{}, err
	}
	t.Environment = env
	return t, nil
}

// TelemetryScope is the target and resources a command reads logs or traces of, and their API scope.
type TelemetryScope struct {
	Target
	Resources []*resourcev1.Resource
	Scope     *observabilityv1.Scope
}

// ResolveTelemetryScope resolves the workspace, its environment as WithEnvironment picks it, and the
// resources called names; no name selects every resource.
func ResolveTelemetryScope(ctx context.Context, cmd *cobra.Command, names []string) (TelemetryScope, error) {
	t, err := ResolveTarget(ctx, cmd)
	if err != nil {
		return TelemetryScope{}, err
	}
	if t, err = t.WithEnvironment(ctx, cmd, false); err != nil {
		return TelemetryScope{}, err
	}
	s := TelemetryScope{
		Target: t,
		Scope:  &observabilityv1.Scope{WorkspaceId: t.WorkspaceID, EnvironmentId: t.Environment.GetId()},
	}
	for _, name := range names {
		resource, serviceErr := t.Service(ctx, name)
		if serviceErr != nil {
			return TelemetryScope{}, serviceErr
		}
		s.Resources = append(s.Resources, resource)
		s.Scope.ResourceIds = append(s.Scope.ResourceIds, resource.GetId())
	}
	return s, nil
}

// Service returns the workspace's service called name.
func (t Target) Service(ctx context.Context, name string) (*resourcev1.Resource, error) {
	return t.resource(ctx, "service", name)
}

// resource returns the workspace's resource called name; its errors call it a kind.
func (t Target) resource(ctx context.Context, kind, name string) (*resourcev1.Resource, error) {
	nameKey := &resourcev1.GetResourceSlugKey{WorkspaceId: t.WorkspaceID, Slug: name}
	req := &resourcev1.GetResourceRequest{
		Key: &resourcev1.GetResourceRequest_SlugKey{SlugKey: nameKey},
	}
	resp, err := t.Clients.Resource.GetResource(ctx, req)
	if connect.CodeOf(err) == connect.CodeNotFound {
		return nil, fmt.Errorf("%s %q not found: %w", kind, name, err)
	}
	if err != nil {
		return nil, fmt.Errorf("get %s %q: %w", kind, name, err)
	}
	return resp.GetResource(), nil
}

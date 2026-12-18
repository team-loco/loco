package cmdutil

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/ui"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	"github.com/team-loco/loco/gen/go/loco/environment/v1/environmentv1connect"
	"github.com/team-loco/loco/internal/locofile"
)

const envVarEnvironment = "LOCO_ENV"

var errNoEnvironments = errors.New("the workspace has no environments; create one with loco environment create")

// OverrideKey is the key of loco.yaml's environment overrides env resolves: its slug, or
// preview for every preview environment.
func OverrideKey(env *environmentv1.Environment) string {
	if env.GetKind() == environmentv1.EnvironmentKind_ENVIRONMENT_KIND_PREVIEW {
		return locofile.PreviewEnvironment
	}
	return env.GetSlug()
}

// EnvironmentChosen reports whether --env or LOCO_ENV names an environment.
func EnvironmentChosen(cmd *cobra.Command) bool {
	return cmd.Flags().Changed("env") || os.Getenv(envVarEnvironment) != ""
}

// ResolveEnvironment picks the environment named or identified by --env or LOCO_ENV, the workspace's
// only environment, or an interactive choice.
func ResolveEnvironment(
	ctx context.Context,
	cmd *cobra.Command,
	client environmentv1connect.EnvironmentServiceClient,
	interactive bool,
	workspaceID string,
) (*environmentv1.Environment, error) {
	name, err := cmd.Flags().GetString("env")
	if err != nil {
		return nil, fmt.Errorf("error reading env flag: %w", err)
	}
	if name == "" {
		name = os.Getenv(envVarEnvironment)
	}

	// Only a name can pick a preview; the only-environment rule and the picker leave them out.
	req := &environmentv1.ListEnvironmentsRequest{WorkspaceId: workspaceID, IncludePreviews: name != ""}

	resp, err := client.ListEnvironments(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	environments := resp.GetEnvironments()
	if len(environments) == 0 {
		return nil, errNoEnvironments
	}

	names := make([]string, 0, len(environments))
	var byID *environmentv1.Environment
	for _, env := range environments {
		envName := env.GetSlug()
		if name != "" && envName == name {
			return env, nil
		}
		if name != "" && env.GetId() == name {
			byID = env
		}
		names = append(names, envName)
	}
	if byID != nil {
		return byID, nil
	}
	listed := strings.Join(names, ", ")
	if name != "" {
		return nil, fmt.Errorf("environment %q not found; the workspace has %s", name, listed)
	}
	if len(environments) == 1 {
		return environments[0], nil
	}
	if !interactive {
		return nil, fmt.Errorf(
			"the workspace has several environments (%s); pick one with --env or %s",
			listed,
			envVarEnvironment,
		)
	}

	options := make([]ui.SelectOption, len(environments))
	for i, env := range environments {
		label := env.GetSlug()
		id := env.GetId()
		options[i] = ui.SelectOption{Label: label, Description: env.GetDescription(), Value: id}
	}
	selected, err := ui.SelectFromList("Select the environment to deploy to", options)
	if err != nil {
		return nil, fmt.Errorf("environment selection canceled: %w", err)
	}
	id, ok := selected.(string)
	if !ok {
		return nil, fmt.Errorf("invalid environment ID: expected string, got %T", selected)
	}
	for _, env := range environments {
		if env.GetId() == id {
			return env, nil
		}
	}
	return nil, fmt.Errorf("environment %q is not one of the workspace's environments", id)
}

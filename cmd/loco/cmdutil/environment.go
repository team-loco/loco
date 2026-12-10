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
)

const envVarEnvironment = "LOCO_ENV"

var errNoEnvironments = errors.New("the workspace has no environments; create one in the web app first")

// DefaultEnvironment is the environment commands use without --env: the one LOCO_ENV names, or the
// workspace's only one. It is nil when a command would have to ask, and an error when LOCO_ENV names
// no environment.
func DefaultEnvironment(environments []*environmentv1.Environment) (*environmentv1.Environment, error) {
	return PickEnvironment(environments, os.Getenv(envVarEnvironment))
}

// PickEnvironment returns the environment whose slug or ID is name, or with no name the only one.
// It is nil when there is no name and several environments, and an error when name matches none.
func PickEnvironment(environments []*environmentv1.Environment, name string) (*environmentv1.Environment, error) {
	if name == "" {
		if len(environments) == 1 {
			return environments[0], nil
		}
		return nil, nil
	}
	var byID *environmentv1.Environment
	for _, env := range environments {
		if env.GetSlug() == name {
			return env, nil
		}
		if env.GetId() == name {
			byID = env
		}
	}
	if byID != nil {
		return byID, nil
	}
	return nil, fmt.Errorf("environment %q not found; the workspace has %s", name, slugList(environments))
}

func slugList(environments []*environmentv1.Environment) string {
	slugs := make([]string, len(environments))
	for i, env := range environments {
		slugs[i] = env.GetSlug()
	}
	return strings.Join(slugs, ", ")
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

	req := &environmentv1.ListEnvironmentsRequest{WorkspaceId: workspaceID}

	resp, err := client.ListEnvironments(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	environments := resp.GetEnvironments()
	if len(environments) == 0 {
		return nil, errNoEnvironments
	}

	picked, err := PickEnvironment(environments, name)
	if err != nil {
		return nil, err
	}
	if picked != nil {
		return picked, nil
	}
	if !interactive {
		return nil, fmt.Errorf(
			"the workspace has several environments (%s); pick one with --env or %s",
			slugList(environments),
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

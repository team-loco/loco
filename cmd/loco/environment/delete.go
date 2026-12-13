package environment

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
)

func newDeleteCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete an environment",
		Long: `Delete an environment by name, slug or ID. It removes the environment with its secrets,
domains and the per-environment settings of the workspace's resources. This cannot be undone.
An environment where any resource has a deployment cannot be deleted; destroy those resources first.`,
		Example: `  loco environment delete staging
  loco env delete staging --yes`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			t, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			list, err := t.Clients.Environment.ListEnvironments(
				ctx, &environmentv1.ListEnvironmentsRequest{WorkspaceId: t.WorkspaceID},
			)
			if err != nil {
				return fmt.Errorf("list environments: %w", err)
			}
			env := findEnvironment(list.GetEnvironments(), args[0])
			if env == nil {
				return fmt.Errorf("environment %q not found", args[0])
			}
			if n := env.GetDeployedResourceCount(); n > 0 {
				return fmt.Errorf(
					"environment %q has deployments of %d resources; destroy them with loco resource destroy first",
					env.GetSlug(), n,
				)
			}
			confirmed, err := cmdutil.Confirm(cmd, fmt.Sprintf(
				"Delete environment %q? This removes its secrets, domains and per-environment settings. It cannot be undone.",
				env.GetSlug(),
			))
			if err != nil || !confirmed {
				return err
			}
			resp, err := t.Clients.Environment.DeleteEnvironment(
				ctx, &environmentv1.DeleteEnvironmentRequest{EnvironmentId: env.GetId()},
			)
			if err != nil {
				return fmt.Errorf("delete environment %q: %w", env.GetSlug(), err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Environment %q deleted.\n", env.GetSlug())
			return err
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmd.Flags().BoolP("yes", "y", false, "Skip confirmation prompt")
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

func findEnvironment(environments []*environmentv1.Environment, name string) *environmentv1.Environment {
	for _, env := range environments {
		if env.GetSlug() == name || env.GetId() == name || env.GetName() == name {
			return env
		}
	}
	return nil
}

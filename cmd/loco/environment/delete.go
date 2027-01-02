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
		Long: `Delete an environment by slug, ID or label. It removes the environment with its secrets,
domains and the per-environment settings of the workspace's resources. This cannot be undone.
An environment cannot be deleted while a service, job or bucket has a deployment in it, or while it
holds a volume, deleted volumes that can still be restored included.

To remove a service, job or bucket from one environment, take it out of loco.yaml and run
loco infra apply --env <environment> --confirm-destructive. The other environments keep it until you
apply that file to them. Removing a bucket deletes its objects in that environment.
loco resource destroy removes a service, job or bucket from every environment, production included,
and deletes a bucket's objects in each.

For a volume, detach it, run loco volume delete <volume> --env <environment>, then run the same with
--now.`,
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
			env, err := findEnvironment(list.GetEnvironments(), args[0])
			if err != nil {
				return err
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

// findEnvironment returns the environment whose slug or ID is ref, else the one labeled ref.
func findEnvironment(environments []*environmentv1.Environment, ref string) (*environmentv1.Environment, error) {
	var labeled []*environmentv1.Environment
	for _, env := range environments {
		if env.GetSlug() == ref || env.GetId() == ref {
			return env, nil
		}
		if env.GetName() == ref {
			labeled = append(labeled, env)
		}
	}
	switch len(labeled) {
	case 0:
		return nil, fmt.Errorf("environment %q not found", ref)
	case 1:
		return labeled[0], nil
	default:
		return nil, fmt.Errorf("%d environments are labeled %q; pass the slug or ID", len(labeled), ref)
	}
}

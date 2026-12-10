package environment

import (
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
)

// BuildEnvironmentCmd creates the "environment" parent command.
func BuildEnvironmentCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "environment",
		Aliases: []string{"env"},
		Short:   "Inspect the workspace's environments",
	}
	cmd.AddCommand(newListCmd())
	return cmd
}

func newListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the workspace's environments",
		Long: `List the workspace's environments. The default column marks the environment commands use
without --env: the one LOCO_ENV names, or the workspace's only one.

Examples:
  loco environment list
  loco env list -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			asJSON, err := cmdutil.JSONOutput(cmd)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			t, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			resp, err := t.Clients.Environment.ListEnvironments(ctx, &environmentv1.ListEnvironmentsRequest{
				WorkspaceId: t.WorkspaceID,
			})
			if err != nil {
				return fmt.Errorf("list environments: %w", err)
			}
			if asJSON {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			if len(resp.GetEnvironments()) == 0 {
				_, err = fmt.Fprintln(cmd.OutOrStdout(), "The workspace has no environments.")
				return err
			}
			fallback, err := cmdutil.DefaultEnvironment(resp.GetEnvironments())
			if err != nil {
				return err
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "NAME\tID\tDEFAULT")
			for _, env := range resp.GetEnvironments() {
				marker := "-"
				if env == fallback {
					marker = "yes"
				}
				fmt.Fprintf(w, "%s\t%s\t%s\n", env.GetSlug(), env.GetId(), marker)
			}
			return w.Flush()
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

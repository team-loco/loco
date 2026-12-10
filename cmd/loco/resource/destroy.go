package resource

import (
	"fmt"
	"log/slog"

	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/ui"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func newDestroyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "destroy <name>",
		Short: "Destroy a service",
		Long: `Destroy a service and all its resources.

Examples:
  loco resource destroy myapp
  loco resource destroy myapp --yes`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			asJSON, err := cmdutil.JSONOutput(cmd)
			if err != nil {
				return err
			}
			name := args[0]

			// Ask before any API call.
			confirmed, err := cmdutil.Confirm(
				cmd, fmt.Sprintf("Are you sure you want to destroy the service '%s'?", name),
			)
			if err != nil || !confirmed {
				return err
			}

			t, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			resource, err := t.Service(ctx, name)
			if err != nil {
				return err
			}
			slog.Debug("destroying service", "resource_id", resource.GetId(), "name", name)

			deleteReq := &resourcev1.DeleteResourceRequest{
				ResourceId: resource.GetId(),
			}

			resp, err := t.Clients.Resource.DeleteResource(ctx, deleteReq)
			if err != nil {
				return fmt.Errorf("failed to destroy service '%s': %w", name, err)
			}
			if asJSON {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}

			successMsg := fmt.Sprintf("\n🎉 Service '%s' destroyed!", name)
			s := lipgloss.NewStyle().
				Bold(true).
				Foreground(ui.Ok).
				Render(successMsg)

			fmt.Fprintln(cmd.OutOrStdout(), s)

			return nil
		},
	}

	cmdutil.AddWorkspaceFlags(cmd)
	cmd.Flags().BoolP("yes", "y", false, "Skip confirmation prompt")
	cmdutil.AddOutputFlag(cmd)

	return cmd
}

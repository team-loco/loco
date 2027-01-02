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
		Short: "Destroy a service, job or bucket",
		Long: `Destroy a service, job or bucket in every environment.

Destroying a bucket deletes every object in it; they cannot be recovered. loco volume delete deletes
a volume.

Examples:
  loco resource destroy myapp
  loco resource destroy myapp --yes`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			name := args[0]

			t, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			resource, err := t.Service(ctx, name)
			if err != nil {
				return err
			}
			if cmdutil.IsVolume(resource) {
				return fmt.Errorf("%s is a volume; loco volume delete %s deletes it", name, name)
			}
			question := fmt.Sprintf("Are you sure you want to destroy '%s' in every environment?", name)
			if cmdutil.IsBucket(resource) {
				question = fmt.Sprintf(
					"Destroy the bucket '%s'? This deletes every object in it, in every environment, "+
						"and they cannot be recovered.",
					name,
				)
			}
			confirmed, err := cmdutil.Confirm(cmd, question)
			if err != nil || !confirmed {
				return err
			}
			slog.Debug("destroying resource", "resource_id", resource.GetId(), "name", name)

			deleteReq := &resourcev1.DeleteResourceRequest{
				ResourceId: resource.GetId(),
			}

			resp, err := t.Clients.Resource.DeleteResource(ctx, deleteReq)
			if err != nil {
				return fmt.Errorf("failed to destroy '%s': %w", name, err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}

			successMsg := fmt.Sprintf("\n🎉 Service '%s' destroyed!", name)
			if cmdutil.IsBucket(resource) {
				successMsg = fmt.Sprintf("\nBucket '%s' and its objects destroyed.", name)
			}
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

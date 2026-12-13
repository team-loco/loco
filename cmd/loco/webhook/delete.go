package webhook

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	webhookv1 "github.com/team-loco/loco/gen/go/loco/webhook/v1"
)

func buildDeleteCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete a webhook and its delivery history",
		Example: `  loco webhook delete <id>
  loco webhook delete <id> --yes`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			target, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			confirmed, err := cmdutil.Confirm(
				cmd, fmt.Sprintf("Delete webhook %s and its deliveries? This cannot be undone.", args[0]),
			)
			if err != nil || !confirmed {
				return err
			}
			resp, err := target.Clients.Webhook.DeleteWebhook(ctx, &webhookv1.DeleteWebhookRequest{
				WorkspaceId: target.WorkspaceID, WebhookId: args[0],
			})
			if err != nil {
				return fmt.Errorf("delete webhook %q: %w", args[0], err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Webhook %s deleted.\n", args[0])
			return nil
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddOutputFlag(cmd)
	cmd.Flags().BoolP("yes", "y", false, "Skip confirmation prompt")
	return cmd
}

package webhook

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	webhookv1 "github.com/team-loco/loco/gen/go/loco/webhook/v1"
)

const maxGracePeriod = 7 * 24 * time.Hour

func buildRotateSecretCmd() *cobra.Command {
	var grace time.Duration
	cmd := &cobra.Command{
		Use:   "rotate-secret <id>",
		Short: "Replace a webhook's signing secret",
		Long: `Replace a webhook's signing secret and show the new one once.

For --grace-period (at most 7 days) deliveries also carry a signature made with the replaced secret, so
the receiver can switch without dropping events.`,
		Example: `  loco webhook rotate-secret <id>
  loco webhook rotate-secret <id> --grace-period 1h`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if grace < 0 || grace > maxGracePeriod || grace%time.Second != 0 {
				return fmt.Errorf("--grace-period must be a whole number of seconds between 0 and %s", maxGracePeriod)
			}
			ctx := cmd.Context()
			target, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			resp, err := target.Clients.Webhook.RotateWebhookSecret(ctx, &webhookv1.RotateWebhookSecretRequest{
				WorkspaceId: target.WorkspaceID, WebhookId: args[0], GracePeriodSeconds: int32(grace.Seconds()),
			})
			if err != nil {
				return fmt.Errorf("rotate secret of webhook %q: %w", args[0], err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Secret of webhook %s rotated.\n", args[0])
			if expires := resp.GetWebhook().GetPreviousSecretExpiresAt(); expires != nil {
				fmt.Fprintf(out, "The previous secret also signs until %s.\n", formatTime(expires))
			}
			printSecret(out, resp.GetSecret())
			return nil
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddOutputFlag(cmd)
	cmd.Flags().DurationVar(&grace, "grace-period", 0, "How long the replaced secret keeps signing (at most 168h)")
	return cmd
}

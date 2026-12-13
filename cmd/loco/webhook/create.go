package webhook

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	webhookv1 "github.com/team-loco/loco/gen/go/loco/webhook/v1"
)

func buildCreateCmd() *cobra.Command {
	var (
		name   string
		events []string
	)
	cmd := &cobra.Command{
		Use:   "create <url>",
		Short: "Create a webhook",
		Long: `Create a webhook that sends the workspace's events to a URL.

Without --events the webhook receives every event. The signing secret is shown once.`,
		Example: `  loco webhook create https://hooks.example.com/loco
  loco webhook create https://hooks.example.com/loco --name "Deploy alerts" --events build.failed,deployment.failed`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			target, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			resp, err := target.Clients.Webhook.CreateWebhook(ctx, &webhookv1.CreateWebhookRequest{
				WorkspaceId: target.WorkspaceID, Url: args[0], Name: name, EventTypes: events,
			})
			if err != nil {
				return fmt.Errorf("create webhook: %w", err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintln(out, "Webhook created.")
			printWebhook(out, resp.GetWebhook())
			printSecret(out, resp.GetSecret())
			return nil
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddOutputFlag(cmd)
	cmd.Flags().StringVar(&name, "name", "", "Label shown in the webhook list")
	cmd.Flags().StringSliceVar(&events, "events", nil, "Event types to send, comma separated (default: every event)")
	return cmd
}

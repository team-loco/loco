package webhook

import (
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	webhookv1 "github.com/team-loco/loco/gen/go/loco/webhook/v1"
)

func buildListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "list",
		Short:   "List the workspace's webhooks",
		Example: `  loco webhook list`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			target, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			resp, err := target.Clients.Webhook.ListWebhooks(ctx, &webhookv1.ListWebhooksRequest{
				WorkspaceId: target.WorkspaceID,
			})
			if err != nil {
				return fmt.Errorf("list webhooks: %w", err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			if len(resp.GetWebhooks()) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No webhooks found.")
				return nil
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "ID\tNAME\tURL\tEVENTS\tCREATED")
			for _, hook := range resp.GetWebhooks() {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n",
					hook.GetId(), hook.GetName(), hook.GetUrl(), eventsLabel(hook.GetEventTypes()),
					formatTime(hook.GetCreatedAt()))
			}
			return w.Flush()
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

package webhook

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	webhookv1 "github.com/team-loco/loco/gen/go/loco/webhook/v1"
)

var errNoChanges = errors.New("nothing to update: pass --url, --name or --events")

func buildUpdateCmd() *cobra.Command {
	var (
		url    string
		name   string
		events []string
	)
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Change a webhook's URL, name or events",
		Long: `Change a webhook. Only the flags you pass change; the rest stay as they are.

--events replaces the event list; --events= with no value sends every event. --name= clears the name.
Pending retries go to the new URL.`,
		Example: `  loco webhook update <id> --url https://hooks.example.com/new
  loco webhook update <id> --events build.failed,build.succeeded
  loco webhook update <id> --events=`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			flags := cmd.Flags()
			if !flags.Changed("url") && !flags.Changed("name") && !flags.Changed("events") {
				return errNoChanges
			}
			ctx := cmd.Context()
			target, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			current, err := target.Clients.Webhook.ListWebhooks(ctx, &webhookv1.ListWebhooksRequest{
				WorkspaceId: target.WorkspaceID,
			})
			if err != nil {
				return fmt.Errorf("list webhooks: %w", err)
			}
			hook := findWebhook(current.GetWebhooks(), args[0])
			if hook == nil {
				return fmt.Errorf("webhook %q not found in the workspace", args[0])
			}
			req := &webhookv1.UpdateWebhookRequest{
				WorkspaceId: target.WorkspaceID, WebhookId: hook.GetId(),
				Url: hook.GetUrl(), Name: hook.GetName(), EventTypes: hook.GetEventTypes(),
			}
			if flags.Changed("url") {
				req.Url = url
			}
			if flags.Changed("name") {
				req.Name = name
			}
			if flags.Changed("events") {
				req.EventTypes = events
			}
			resp, err := target.Clients.Webhook.UpdateWebhook(ctx, req)
			if err != nil {
				return fmt.Errorf("update webhook %q: %w", args[0], err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Webhook updated.")
			printWebhook(cmd.OutOrStdout(), resp.GetWebhook())
			return nil
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddOutputFlag(cmd)
	cmd.Flags().StringVar(&url, "url", "", "New endpoint URL")
	cmd.Flags().StringVar(&name, "name", "", "New label; empty clears it")
	cmd.Flags().StringSliceVar(&events, "events", nil, "New event types, comma separated; empty sends every event")
	return cmd
}

func findWebhook(hooks []*webhookv1.Webhook, id string) *webhookv1.Webhook {
	for _, hook := range hooks {
		if hook.GetId() == id {
			return hook
		}
	}
	return nil
}

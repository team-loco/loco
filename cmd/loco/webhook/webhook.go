package webhook

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"
	webhookv1 "github.com/team-loco/loco/gen/go/loco/webhook/v1"
)

const allEvents = "all events"

// BuildWebhookCmd creates the "webhook" parent command with all subcommands.
func BuildWebhookCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "webhook",
		Short: "Manage workspace webhooks",
		Long: `Commands for creating, changing and inspecting the webhooks of a workspace.

A webhook sends the workspace's events to an HTTPS URL, signed with a secret the API shows once when it
creates or rotates it.`,
		Example: `  # Send failed builds to a URL
  loco webhook create https://hooks.example.com/loco --events build.failed

  # List the workspace's webhooks
  loco webhook list

  # Show the recent deliveries of a webhook
  loco webhook deliveries <webhook-id>`,
	}
	cmd.AddCommand(
		buildCreateCmd(),
		buildListCmd(),
		buildUpdateCmd(),
		buildDeleteCmd(),
		buildRotateSecretCmd(),
		buildDeliveriesCmd(),
		buildRedeliverCmd(),
	)
	return cmd
}

func eventsLabel(eventTypes []string) string {
	if len(eventTypes) == 0 {
		return allEvents
	}
	return strings.Join(eventTypes, ",")
}

func formatTime(ts interface{ AsTime() time.Time }) string {
	return ts.AsTime().UTC().Format(time.RFC3339)
}

func printWebhook(out io.Writer, hook *webhookv1.Webhook) {
	fmt.Fprintf(out, "ID: %s\n", hook.GetId())
	if hook.GetName() != "" {
		fmt.Fprintf(out, "Name: %s\n", hook.GetName())
	}
	fmt.Fprintf(out, "URL: %s\n", hook.GetUrl())
	fmt.Fprintf(out, "Events: %s\n", eventsLabel(hook.GetEventTypes()))
}

// printSecret shows a signing secret the API has just returned.
func printSecret(out io.Writer, secret string) {
	fmt.Fprintf(out, "Secret: %s\n\n", secret)
	fmt.Fprintln(out, "Save this secret now; it is shown once.")
}

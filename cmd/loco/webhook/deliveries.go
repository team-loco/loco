package webhook

import (
	"errors"
	"fmt"
	"strconv"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/paginate"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	webhookv1 "github.com/team-loco/loco/gen/go/loco/webhook/v1"
)

var errLimit = errors.New("--limit must be at least 1")

func buildDeliveriesCmd() *cobra.Command {
	var (
		status string
		limit  int
	)
	cmd := &cobra.Command{
		Use:   "deliveries <id>",
		Short: "List a webhook's recent deliveries, newest first",
		Long: `List a webhook's recent deliveries, newest first. The API keeps 30 days of history.

--status keeps only pending, succeeded or failed deliveries.`,
		Example: `  loco webhook deliveries <id>
  loco webhook deliveries <id> --status failed -n 50`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if limit < 1 {
				return errLimit
			}
			ctx := cmd.Context()
			target, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			deliveries, err := paginate.First(limit, func(token string) ([]*webhookv1.WebhookDelivery, string, error) {
				req := &webhookv1.ListWebhookDeliveriesRequest{
					WorkspaceId: target.WorkspaceID, WebhookId: args[0], Status: status, PageToken: token,
				}
				resp, listErr := target.Clients.Webhook.ListWebhookDeliveries(ctx, req)
				if listErr != nil {
					return nil, "", listErr
				}
				return resp.GetDeliveries(), resp.GetNextPageToken(), nil
			})
			if err != nil {
				return fmt.Errorf("list deliveries of webhook %q: %w", args[0], err)
			}
			if cmdutil.JSONOutput(cmd) {
				listing := &webhookv1.ListWebhookDeliveriesResponse{Deliveries: deliveries}
				return cmdutil.WriteJSON(cmd.OutOrStdout(), listing)
			}
			if len(deliveries) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No deliveries found.")
				return nil
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "TIME\tEVENT\tSTATUS\tHTTP\tATTEMPTS\tERROR\tID")
			for _, d := range deliveries {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n", formatTime(d.GetCreatedAt()), d.GetEventType(),
					d.GetStatus(), httpStatus(d.GetLastStatusCode()), d.GetAttempts(), d.GetLastError(), d.GetId())
			}
			return w.Flush()
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddOutputFlag(cmd)
	cmd.Flags().StringVar(&status, "status", "", "Only deliveries with this status: pending, succeeded, failed")
	cmd.Flags().IntVarP(&limit, "limit", "n", 20, "Most deliveries to show")
	return cmd
}

// httpStatus is the receiver's last HTTP status, or "-" when the last attempt got no response.
func httpStatus(code int32) string {
	if code == 0 {
		return "-"
	}
	return strconv.Itoa(int(code))
}

func buildRedeliverCmd() *cobra.Command {
	var webhookID string
	cmd := &cobra.Command{
		Use:   "redeliver <delivery-id>",
		Short: "Send a succeeded or failed delivery again",
		Long: `Send a succeeded or failed delivery again with the same Webhook-Id, restarting its retry schedule.
A pending delivery is refused.`,
		Example: `  loco webhook redeliver <delivery-id> --webhook <webhook-id>`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			target, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			req := &webhookv1.RedeliverWebhookDeliveryRequest{
				WorkspaceId: target.WorkspaceID, WebhookId: webhookID, DeliveryId: args[0],
			}
			resp, err := target.Clients.Webhook.RedeliverWebhookDelivery(ctx, req)
			if err != nil {
				return fmt.Errorf("redeliver %q: %w", args[0], err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Delivery %s queued again.\n", args[0])
			return nil
		},
	}
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddOutputFlag(cmd)
	cmd.Flags().StringVar(&webhookID, "webhook", "", "ID of the webhook the delivery belongs to")
	if err := cmd.MarkFlagRequired("webhook"); err != nil {
		panic(err)
	}
	return cmd
}

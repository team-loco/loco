package org

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
)

func buildInvitationCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "invitation",
		Short: "Manage invitations to an organization",
		Long:  "Commands for inviting people to the current organization and managing the invitations still open.",
	}
	cmd.AddCommand(
		buildInvitationListCmd(),
		buildInvitationCreateCmd(),
		buildInvitationResendCmd(),
		buildInvitationRevokeCmd(),
	)
	return cmd
}

func buildInvitationResendCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "resend <id>",
		Short: "Resend a pending invitation",
		Long:  "Extend a pending invitation's expiry and record a resend. Use 'loco org invitation list' to find the ID.",
		Args:  cobra.ExactArgs(1),
		Example: `  # Resend an invitation
  loco org invitation resend 0198c2d4-1111-7000-8000-000000000001`,
		RunE: func(cmd *cobra.Command, args []string) error {
			target, err := cmdutil.ResolveLogin(cmd)
			if err != nil {
				return err
			}
			resp, err := target.Clients.Org.ResendInvitation(cmd.Context(), &orgv1.ResendInvitationRequest{Id: args[0]})
			if err != nil {
				return fmt.Errorf("unable to resend invitation %s: %w", args[0], err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			invitation := resp.GetInvitation()
			fmt.Fprintf(cmd.OutOrStdout(), "Invitation %s resent.\n", args[0])
			expires := invitation.GetExpiresAt().AsTime().Local().Format(invitationTimeLayout)
			fmt.Fprintf(cmd.OutOrStdout(), "Expires: %s\n", expires)
			fmt.Fprintf(cmd.OutOrStdout(), "Link: %s\n", invitation.GetLink())
			return nil
		},
	}
	cmd.Flags().String("host", "", "API host URL")
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

// hidden keeps a command reachable under a former name without listing it in help.
func hidden(cmd *cobra.Command, use string) *cobra.Command {
	cmd.Use = use
	cmd.Hidden = true
	return cmd
}

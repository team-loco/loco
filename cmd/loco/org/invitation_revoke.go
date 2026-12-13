package org

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
)

func buildInvitationRevokeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "revoke <id>",
		Short: "Revoke a pending invitation",
		Long:  "Revoke a pending invitation by ID. Use 'loco org invitation list' to find the ID.",
		Args:  cobra.ExactArgs(1),
		Example: `  # Revoke an invitation
  loco org invitation revoke 0198c2d4-1111-7000-8000-000000000001`,
		RunE: func(cmd *cobra.Command, args []string) error {
			target, err := cmdutil.ResolveLogin(cmd)
			if err != nil {
				return err
			}
			client := target.Clients.Org
			request := &orgv1.RevokeInvitationRequest{Id: args[0]}
			resp, err := client.RevokeInvitation(cmd.Context(), request)
			if err != nil {
				return fmt.Errorf("unable to revoke invitation %s: %w", args[0], err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Invitation %s revoked.\n", args[0])
			return nil
		},
	}
	cmd.Flags().String("host", "", "API host URL")
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

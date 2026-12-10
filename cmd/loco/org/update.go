package org

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
)

var errNoUpdateFlags = errors.New("at least one update flag is required (e.g., --new-name)")

func buildUpdateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "update <name-or-id>",
		Short: "Update an organization",
		Long:  "Update an organization's properties.",
		Args:  cobra.ExactArgs(1),
		Example: `  # Rename an organization
  loco org update my-org --new-name new-org-name`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			asJSON, err := cmdutil.JSONOutput(cmd)
			if err != nil {
				return err
			}

			newName, err := cmd.Flags().GetString("new-name")
			if err != nil {
				return fmt.Errorf("failed to get new-name flag: %w", err)
			}
			if newName == "" {
				return errNoUpdateFlags
			}

			target, err := cmdutil.ResolveLogin(cmd)
			if err != nil {
				return err
			}

			org, err := cmdutil.FindUserOrg(ctx, target.Clients, args[0])
			if err != nil {
				return err
			}

			updateReq := &orgv1.UpdateOrgRequest{
				OrgId: org.GetId(),
				Name:  &newName,
			}

			resp, err := target.Clients.Org.UpdateOrg(ctx, updateReq)
			if err != nil {
				return fmt.Errorf("failed to update organization: %w", err)
			}

			if asJSON {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}

			fmt.Fprintf(cmd.OutOrStdout(), "Organization updated successfully.\n")
			return nil
		},
	}

	cmd.Flags().String("host", "", "API host URL")
	cmd.Flags().String("new-name", "", "New name for the organization")
	cmdutil.AddOutputFlag(cmd)

	return cmd
}

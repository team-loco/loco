package token

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	tokenv1 "github.com/team-loco/loco/gen/go/loco/token/v1"
)

func buildDeleteCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete an API token",
		Long:  "Delete (revoke) an access token by name.",
		Args:  cobra.ExactArgs(1),
		Example: `  # Delete a personal token (with confirmation)
  loco token delete my-ci-token

  # Delete without confirmation
  loco token delete my-ci-token --yes

  # Delete an organization token
  loco token delete org-token --entity-type org --entity-id <organization-id>`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			asJSON, err := cmdutil.JSONOutput(cmd)
			if err != nil {
				return err
			}

			target, err := cmdutil.ResolveLogin(cmd)
			if err != nil {
				return err
			}

			name := args[0]

			entityTypeStr, err := cmd.Flags().GetString("entity-type")
			if err != nil {
				return fmt.Errorf("failed to get entity-type flag: %w", err)
			}
			requestedEntityID, err := cmd.Flags().GetString("entity-id")
			if err != nil {
				return fmt.Errorf("failed to get entity-id flag: %w", err)
			}

			entityType, err := parseEntityType(entityTypeStr)
			if err != nil {
				return err
			}

			entityID, err := resolveEntityID(ctx, target.Clients.User, entityType, entityTypeStr, requestedEntityID)
			if err != nil {
				return err
			}

			confirmed, err := cmdutil.Confirm(
				cmd, fmt.Sprintf("Are you sure you want to delete token %q? This cannot be undone.", name),
			)
			if err != nil || !confirmed {
				return err
			}

			req := &tokenv1.RevokeTokenRequest{
				Name:       name,
				EntityType: entityType,
				EntityId:   entityID,
			}

			resp, err := target.Clients.Token.RevokeToken(ctx, req)
			if err != nil {
				return fmt.Errorf("failed to delete token: %w", err)
			}

			if asJSON {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}

			fmt.Fprintf(cmd.OutOrStdout(), "Token %q deleted successfully.\n", name)
			return nil
		},
	}

	cmd.Flags().String("host", "", "API host URL")
	cmd.Flags().BoolP("yes", "y", false, "Skip confirmation prompt")
	cmdutil.AddOutputFlag(cmd)
	cmd.Flags().String("entity-type", "user", "Entity type: user, org, workspace, resource")
	cmd.Flags().String("entity-id", "", "Entity ID (defaults to current user for user type)")

	return cmd
}

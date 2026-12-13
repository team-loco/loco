package org

import (
	"github.com/spf13/cobra"
)

// BuildOrgCmd creates the "org" parent command with all subcommands.
func BuildOrgCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "org",
		Short: "Manage organizations",
		Long:  "Commands for creating, listing, and managing organizations.",
		Example: `  # List all organizations
  loco org list

  # Create a new organization
  loco org create my-org

  # Rename an organization
  loco org update my-org --new-name new-org

  # Delete an organization
  loco org delete my-org

  # Show the organization's count limits
  loco org limits

  # List the members and change a role
  loco org member list
  loco org member set-role dev@example.com admin

  # Invite someone to the current organization
  loco org invitation create dev@example.com`,
	}

	cmd.AddCommand(
		buildListCmd(),
		buildCreateCmd(),
		buildDeleteCmd(),
		buildUpdateCmd(),
		buildLimitsCmd(),
		buildMemberCmd(),
		buildInvitationCmd(),
		hidden(buildInvitationCreateCmd(), "invite <email>"),
		hidden(buildInvitationListCmd(), "invitations"),
		hidden(buildInvitationRevokeCmd(), "revoke-invite <id>"),
	)

	return cmd
}

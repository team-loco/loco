package org

import (
	"github.com/spf13/cobra"
)

// timeLayout formats timestamps in the org commands' tables.
const timeLayout = "2006-01-02 15:04"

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
	)

	return cmd
}

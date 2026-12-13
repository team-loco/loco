package org

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/paginate"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	"github.com/team-loco/loco/gen/go/loco/org/v1/orgv1connect"
)

const (
	memberTablePadding = 2
	memberDateLayout   = time.DateOnly
	adminScope         = "admin"
	memberRole         = "member"
)

var errNoSuchMember = errors.New("no member with that email")

func buildMemberCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "member",
		Short: "Manage the members of an organization",
		Long:  "Commands for listing the members of the current organization, changing their role and removing them.",
	}
	cmd.AddCommand(buildMemberListCmd(), buildMemberSetRoleCmd(), buildMemberRemoveCmd())
	return cmd
}

func buildMemberListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   listUse,
		Short: "List the members of an organization",
		Long:  "List the members of an organization with their role, the date they joined and their last sign-in.",
		Args:  cobra.NoArgs,
		Example: `  # List the members of the current organization
  loco org member list`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			target, err := cmdutil.ResolveLogin(cmd)
			if err != nil {
				return err
			}
			orgID, err := cmdutil.ResolveOrgID(cmd, target.Clients)
			if err != nil {
				return err
			}
			members, err := listMembers(cmd.Context(), target.Clients.Org, orgID)
			if err != nil {
				return fmt.Errorf("unable to list members: %w", err)
			}

			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), &orgv1.ListOrgMembersResponse{Members: members})
			}
			table := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, memberTablePadding, ' ', 0)
			fmt.Fprintln(table, "EMAIL\tNAME\tROLE\tSCOPES\tJOINED\tLAST SIGN-IN")
			for _, member := range members {
				lastSignIn := "never"
				if member.GetLastLoginAt() != nil {
					lastSignIn = member.GetLastLoginAt().AsTime().Local().Format(invitationTimeLayout)
				}
				fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\n",
					member.GetUser().GetEmail(),
					member.GetUser().GetName(),
					memberRoleName(member),
					strings.Join(member.GetScopes(), ","),
					member.GetJoinedAt().AsTime().Local().Format(memberDateLayout),
					lastSignIn,
				)
			}
			return table.Flush()
		},
	}
	cmdutil.AddOrgFlags(cmd)
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

func buildMemberSetRoleCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "set-role <email> <admin|member>",
		Short: "Change a member's role",
		Long: "Set an existing member to admin (scopes read, write and admin) or member (scope member only). " +
			"Workspace and resource grants stay unchanged. The organization keeps at least one active admin.",
		Args: cobra.ExactArgs(2), //nolint:mnd // email and role
		Example: `  # Make a member an admin
  loco org member set-role dev@example.com admin

  # Return an admin to member
  loco org member set-role dev@example.com member`,
		RunE: func(cmd *cobra.Command, args []string) error {
			role, err := parseOrgRole(args[1])
			if err != nil {
				return err
			}
			target, err := cmdutil.ResolveLogin(cmd)
			if err != nil {
				return err
			}
			orgID, err := cmdutil.ResolveOrgID(cmd, target.Clients)
			if err != nil {
				return err
			}
			userID, err := memberUserID(cmd.Context(), target.Clients.Org, orgID, args[0])
			if err != nil {
				return err
			}
			resp, err := target.Clients.Org.SetOrgMemberRole(cmd.Context(), &orgv1.SetOrgMemberRoleRequest{
				OrgId:  orgID,
				UserId: userID,
				Role:   role,
			})
			if err != nil {
				return fmt.Errorf("unable to set the role of %s: %w", args[0], err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s is now %s.\n", args[0], strings.ToLower(args[1]))
			return nil
		},
	}
	cmdutil.AddOrgFlags(cmd)
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

func buildMemberRemoveCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "remove <email>",
		Short: "Remove a member from an organization",
		Long: "Remove a member from an organization. This also removes every workspace and resource grant " +
			"they hold in it. The organization keeps at least one active admin.",
		Args: cobra.ExactArgs(1),
		Example: `  # Remove a member (with confirmation prompt)
  loco org member remove dev@example.com

  # Remove a member without confirmation
  loco org member remove dev@example.com --yes`,
		RunE: func(cmd *cobra.Command, args []string) error {
			target, err := cmdutil.ResolveLogin(cmd)
			if err != nil {
				return err
			}
			orgID, err := cmdutil.ResolveOrgID(cmd, target.Clients)
			if err != nil {
				return err
			}
			userID, err := memberUserID(cmd.Context(), target.Clients.Org, orgID, args[0])
			if err != nil {
				return err
			}
			confirmed, err := cmdutil.Confirm(
				cmd, fmt.Sprintf("Are you sure you want to remove %s from the organization?", args[0]),
			)
			if err != nil || !confirmed {
				return err
			}
			resp, err := target.Clients.Org.RemoveOrgMember(cmd.Context(), &orgv1.RemoveOrgMemberRequest{
				OrgId:  orgID,
				UserId: userID,
			})
			if err != nil {
				return fmt.Errorf("unable to remove %s: %w", args[0], err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Removed %s.\n", args[0])
			return nil
		},
	}
	cmdutil.AddOrgFlags(cmd)
	cmd.Flags().BoolP("yes", "y", false, "Skip confirmation prompt")
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

func listMembers(ctx context.Context, client orgv1connect.OrgServiceClient, orgID string) ([]*orgv1.OrgMember, error) {
	return paginate.All(func(token string) ([]*orgv1.OrgMember, string, error) {
		resp, err := client.ListOrgMembers(ctx, &orgv1.ListOrgMembersRequest{OrgId: orgID, PageToken: token})
		if err != nil {
			return nil, "", err
		}
		return resp.GetMembers(), resp.GetNextPageToken(), nil
	})
}

// memberUserID returns the ID of the member with the given email, ignoring case.
func memberUserID(ctx context.Context, client orgv1connect.OrgServiceClient, orgID, email string) (string, error) {
	members, err := listMembers(ctx, client, orgID)
	if err != nil {
		return "", fmt.Errorf("unable to list members: %w", err)
	}
	for _, member := range members {
		if strings.EqualFold(member.GetUser().GetEmail(), email) {
			return member.GetUser().GetId(), nil
		}
	}
	return "", fmt.Errorf("%w: %s", errNoSuchMember, email)
}

func parseOrgRole(name string) (orgv1.OrgRole, error) {
	switch strings.ToLower(name) {
	case adminScope:
		return orgv1.OrgRole_ORG_ROLE_ADMIN, nil
	case memberRole:
		return orgv1.OrgRole_ORG_ROLE_MEMBER, nil
	}
	return orgv1.OrgRole_ORG_ROLE_UNSPECIFIED, fmt.Errorf("unknown role %q; use admin or member", name)
}

func memberRoleName(member *orgv1.OrgMember) string {
	if slices.Contains(member.GetScopes(), adminScope) {
		return adminScope
	}
	return memberRole
}

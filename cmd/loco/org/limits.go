package org

import (
	"fmt"
	"slices"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
)

const limitsTablePadding = 2

func buildLimitsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "limits",
		Short: "Show the organization's count limits",
		Long: "Show the count limits that apply to an organization and which of them an administrator overrode for it. " +
			"The others come from the installation.",
		Args: cobra.NoArgs,
		Example: `  # Show the current organization's limits
  loco org limits`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			target, err := cmdutil.ResolveLogin(cmd)
			if err != nil {
				return err
			}
			orgID, err := cmdutil.ResolveOrgID(cmd, target.Clients)
			if err != nil {
				return err
			}
			resp, err := target.Clients.Org.GetOrgLimits(cmd.Context(), &orgv1.GetOrgLimitsRequest{OrgId: orgID})
			if err != nil {
				return fmt.Errorf("unable to get organization limits: %w", err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}

			limits := resp.GetLimits()
			table := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, limitsTablePadding, ' ', 0)
			fmt.Fprintln(table, "LIMIT\tVALUE\tSOURCE")
			counts := limits.GetLimits().ProtoReflect()
			fields := counts.Descriptor().Fields()
			for i := range fields.Len() {
				field := fields.Get(i)
				source := "default"
				if slices.Contains(limits.GetOverridden(), string(field.Name())) {
					source = "override"
				}
				fmt.Fprintf(table, "%s\t%d\t%s\n", field.Name(), counts.Get(field).Int(), source)
			}
			if err := table.Flush(); err != nil {
				return err
			}
			if limits.GetReason() != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "\nLast change by %s on %s: %s\n",
					limits.GetUpdatedBy(),
					limits.GetUpdatedAt().AsTime().Local().Format(invitationTimeLayout),
					limits.GetReason(),
				)
			}
			return nil
		},
	}
	cmdutil.AddOrgFlags(cmd)
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

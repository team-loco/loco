// Package audit lists the installation-wide audit log.
package audit

import (
	"fmt"
	"text/tabwriter"
	"time"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/internal/auth"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
)

func BuildAuditCmd() *cobra.Command {
	var org, actorID, actorType string
	var actions []string
	var installationOnly bool
	var limit int32
	command := &cobra.Command{
		Use:   "audit",
		Short: "List recent audit records of every organization and the installation (requires system admin)",
		Example: "  locoadm audit --installation-only\n" +
			"  locoadm audit --org 0192... --action org.suspended",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if org != "" {
				if _, err := uuid.Parse(org); err != nil {
					return fmt.Errorf("invalid organization ID: %w", err)
				}
			}
			if actorID != "" {
				if _, err := uuid.Parse(actorID); err != nil {
					return fmt.Errorf("invalid actor ID: %w", err)
				}
			}
			login, err := auth.ResolveLogin(cmd)
			if err != nil {
				return err
			}
			listed, err := login.Clients.AuditAdmin.ListAudit(cmd.Context(), &adminv1.ListAuditRequest{
				OrgId: org, InstallationOnly: installationOnly, Actions: actions, ActorId: actorID,
				ActorType: actorType, PageSize: limit,
			})
			if err != nil {
				return fmt.Errorf("unable to list audit records: %w", err)
			}
			table := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(table, "TIME\tACTION\tORGANIZATION\tPRINCIPAL")
			for _, record := range listed.GetRecords() {
				fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", record.GetOccurredAt().AsTime().Format(time.RFC3339),
					record.GetAction(), orDash(record.GetOrgId()), principal(record))
			}
			return table.Flush()
		},
	}
	command.Flags().String("host", "", "API host URL")
	command.Flags().StringVar(&org, "org", "", "Only the records of this organization ID")
	command.Flags().BoolVar(
		&installationOnly, "installation-only", false, "Only the records that belong to no organization",
	)
	command.Flags().StringSliceVar(
		&actions, "action", nil, "Only records of this action, such as org.suspended; repeatable",
	)
	command.Flags().StringVar(&actorID, "actor-id", "", "Only the records of this user or API token ID")
	command.Flags().StringVar(
		&actorType, "actor-type", "", "Only the records of principals of this type: user, api_token or system",
	)
	command.Flags().Int32Var(&limit, "limit", 100, "Number of records to list, at most 500")
	command.MarkFlagsMutuallyExclusive("org", "installation-only")
	return command
}

// principal names who acted; an operator's change in an organization reads "Loco admin".
func principal(record *auditv1.AuditRecord) string {
	name := record.GetPrincipal().GetEmail()
	if name == "" {
		name = record.GetPrincipal().GetName()
	}
	if name == "" {
		name = record.GetPrincipal().GetType()
	}
	if record.GetActedAsOperator() {
		return name + " (Loco admin)"
	}
	return name
}

func orDash(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

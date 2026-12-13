// Package audit reads an organization's audit log.
package audit

import "github.com/spf13/cobra"

// BuildAuditCmd creates the "audit" parent command.
func BuildAuditCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "audit",
		Short: "Read the organization's audit log",
	}
	cmd.AddCommand(newListCmd())
	return cmd
}

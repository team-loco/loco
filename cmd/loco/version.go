package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/internal/update"
)

// newVersionCmd prints what --version prints, followed by the same newer-release notice.
func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "version",
		Short:       "Print the loco version",
		Args:        cobra.NoArgs,
		Annotations: map[string]string{skipVersionCheckKey: "true"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			root := cmd.Root()
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s version %s\n", root.Name(), root.Version); err != nil {
				return err
			}
			reportNewerRelease(cmd.Context(), cmd.ErrOrStderr(), update.ReleasesURL, root.Version)
			return nil
		},
	}
}

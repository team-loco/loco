package initialize

import (
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/gitops"
)

func Command() *cobra.Command {
	var options gitops.InitOptions
	command := &cobra.Command{
		Use:   "init",
		Short: "Write starter Helm values and Secrets of a new installation, for you to fill in",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := gitops.Init(options); err != nil {
				return err
			}
			written := "Installation files"
			if options.Flux {
				written = "GitOps repository"
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "%s written to %s\nTo fill in the settings, follow %s\n",
				written, options.Output, filepath.Join(options.Output, "README.md"))
			return err
		},
	}
	command.Flags().StringVar(&options.Output, "output", "", "New directory for the files")
	command.Flags().
		BoolVar(&options.SingleCluster, "single-cluster", false, "Run the control plane and worker on one cluster")
	command.Flags().StringVar(&options.Name, "name", "local", "Cluster directory name for --single-cluster")
	command.Flags().BoolVar(&options.Flux, "flux", false, "Write a GitOps repository that installs Loco through Flux")
	command.Flags().StringVar(
		&options.Bundle, "bundle", "", "Platform OCI reference pinned by SHA-256 digest, required with --flux")
	if err := command.MarkFlagRequired("output"); err != nil {
		panic(err)
	}
	return command
}

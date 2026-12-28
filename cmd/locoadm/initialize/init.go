package initialize

import (
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/internal/starter"
)

func Command() *cobra.Command {
	var options starter.Options
	command := &cobra.Command{
		Use:   "init",
		Short: "Write starter Helm values and Secrets of a new installation, for you to fill in",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := starter.Init(options); err != nil {
				return err
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(),
				"Installation files written to %s\nTo fill in the settings, follow %s\n",
				options.Output, filepath.Join(options.Output, "README.md"))
			return err
		},
	}
	command.Flags().StringVar(&options.Output, "output", "", "New directory for the files")
	command.Flags().
		BoolVar(&options.SingleCluster, "single-cluster", false, "Run the control plane and worker on one cluster")
	command.Flags().StringVar(&options.Name, "name", "local", "Cluster directory name for --single-cluster")
	if err := command.MarkFlagRequired("output"); err != nil {
		panic(err)
	}
	return command
}

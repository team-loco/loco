package resource

import (
	"github.com/spf13/cobra"
)

// BuildResourceCmd creates the "resource" parent command with all subcommands.
func BuildResourceCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "resource",
		Aliases: []string{"r"},
		Short:   "Manage resources",
		Long:    "Commands for deploying, scaling, and managing resources on Loco.",
	}

	cmd.AddCommand(
		newListCmd(),
		newScaleCmd(),
		newRestartCmd(),
		newCancelCmd(),
		newStatusCmd(),
		newLogsCmd(),
		newEventsCmd(),
		newDestroyCmd(),
		newRunsCmd(),
		newRunNowCmd(),
		newPauseCmd(true),
		newPauseCmd(false),
	)

	return cmd
}

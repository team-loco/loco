package resource

import (
	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/event"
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
		newOpenCmd(),
		newLogsCmd(),
		event.NewResourceEventsCmd(),
		newDestroyCmd(),
		newRunsCmd(),
		newRunNowCmd(),
		newPauseCmd(true),
		newPauseCmd(false),
		newRotateKeysCmd(),
		newOutputsCmd(),
	)

	return cmd
}

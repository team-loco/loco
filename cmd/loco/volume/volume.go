// Package volume holds the loco volume commands.
package volume

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/loco/cmdutil"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// BuildVolumeCmd creates the "volume" parent command.
func BuildVolumeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "volume",
		Short: "Create, resize, delete and restore volumes, and list their backups",
		Long: `Create, resize, delete and restore volumes, and list their backups. A volume is a disk in one region
that keeps the files of one service or job across deploys and restarts.

Attach a volume to a service or job in loco.yaml or in the dashboard.
loco resource status <volume> shows its state, region, size, used space and the service or job it is
attached to.`,
	}
	cmd.AddCommand(newListCmd(), newCreateCmd(), newResizeCmd(), newDeleteCmd(), newRestoreCmd(),
		newBackupsCmd())
	return cmd
}

func addTargetFlags(cmd *cobra.Command) {
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddEnvironmentFlag(cmd)
	cmdutil.AddOutputFlag(cmd)
}

// volumeTarget is a volume in one environment.
type volumeTarget struct {
	cmdutil.Target

	id       string
	settings *resourcev1.ResourceEnvironment
}

// resolveEnvironment finds the workspace and environment the command's flags select.
func resolveEnvironment(cmd *cobra.Command) (cmdutil.Target, error) {
	t, err := cmdutil.ResolveTarget(cmd.Context(), cmd)
	if err != nil {
		return cmdutil.Target{}, err
	}
	return t.WithEnvironment(cmd.Context(), cmd, false)
}

// resolveVolume finds the volume called name in the environment the command's flags select.
func resolveVolume(cmd *cobra.Command, name string) (volumeTarget, error) {
	t, err := resolveEnvironment(cmd)
	if err != nil {
		return volumeTarget{}, err
	}
	volume, err := t.Volume(cmd.Context(), name)
	if err != nil {
		return volumeTarget{}, err
	}
	settings := cmdutil.EnvironmentVolume(volume, t.Environment.GetId())
	if settings == nil {
		return volumeTarget{}, fmt.Errorf("volume %s does not exist in %s", name, t.Environment.GetSlug())
	}
	return volumeTarget{Target: t, id: volume.GetId(), settings: settings}, nil
}

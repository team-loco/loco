package volume

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/loco/cmdutil"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func newRestoreCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "restore <volume>",
		Short: "Restore a deleted volume whose files still exist",
		Long: `Restore a deleted volume with its files, while Loco still keeps them. loco volume list shows when the
files of a deleted volume are deleted. Attach the volume to a service or job again to use it.

--env or LOCO_ENV names the environment; a workspace with a single environment uses it.`,
		Example: "  loco volume restore pgdata",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			t, err := resolveVolume(cmd, name)
			if err != nil {
				return err
			}
			resp, err := t.Clients.Resource.RestoreVolume(cmd.Context(), &resourcev1.RestoreVolumeRequest{
				ResourceId: t.id, EnvironmentId: t.Environment.GetId(),
			})
			if err != nil {
				return fmt.Errorf("restore volume %s: %w", name, err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			_, err = fmt.Fprintf(
				cmd.OutOrStdout(), "Restored volume %s with its files in %s.\n", name, t.Environment.GetSlug(),
			)
			return err
		},
	}
	addTargetFlags(cmd)
	return cmd
}

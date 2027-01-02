package volume

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/loco/cmdutil"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func newBackupCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "backup <volume>",
		Short: "Back up a volume now",
		Long: `Back up a volume now, in addition to its daily backups. The volume's region makes the backup as soon as
it has room for it, and the service or job that uses the volume keeps running. While a backup you asked for
waits or is being made, asking again changes nothing.

Loco keeps the last 7 backups made this way, apart from the daily ones. loco volume backups <volume> shows how
the backup goes.

--env or LOCO_ENV names the environment; a workspace with a single environment uses it.`,
		Example: "  loco volume backup pgdata",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			t, err := resolveVolume(cmd, name)
			if err != nil {
				return err
			}
			resp, err := t.Clients.Resource.TriggerVolumeBackup(cmd.Context(), &resourcev1.TriggerVolumeBackupRequest{
				ResourceId: t.id, EnvironmentId: t.Environment.GetId(),
			})
			if err != nil {
				return fmt.Errorf("back up volume %s: %w", name, err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(),
				"Region %s backs up volume %s as soon as it has room. loco volume backups %s shows how it goes.\n",
				t.settings.GetSpec().GetVolume().GetRegion(), name, name)
			return err
		},
	}
	addTargetFlags(cmd)
	return cmd
}

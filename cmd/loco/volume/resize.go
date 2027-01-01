package volume

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/loco/cmdutil"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func newResizeCmd() *cobra.Command {
	var size string
	cmd := &cobra.Command{
		Use:   "resize <volume>",
		Short: "Change the size of a volume",
		Long: `Change the size of a volume. It cannot get smaller than the disk it has or that its region has begun
to make larger. The service or job that uses it keeps running.

For a volume that loco.yaml manages, change the size in the file too; until then loco infra plan
shows or refuses the size in it.

--env or LOCO_ENV names the environment; a workspace with a single environment uses it.`,
		Example: "  loco volume resize pgdata --size 20Gi",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			sizeGiB, err := parseSize(size)
			if err != nil {
				return err
			}
			t, err := resolveVolume(cmd, name)
			if err != nil {
				return err
			}
			resp, err := t.Clients.Resource.UpdateResource(cmd.Context(), &resourcev1.UpdateResourceRequest{
				ResourceId: t.id, EnvironmentId: t.Environment.GetId(),
				VolumeSizeGib: &sizeGiB, Revision: t.settings.GetRevision(),
			})
			if err != nil {
				return fmt.Errorf("resize volume %s: %w", name, err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(),
				"Changing volume %s in %s to %d GiB. loco resource status %s shows when it is ready.\n",
				name, t.Environment.GetSlug(), sizeGiB, name)
			return err
		},
	}
	addTargetFlags(cmd)
	cmd.Flags().StringVar(&size, "size", "", "New size in whole gibibytes, such as 20Gi (required)")
	if err := cmd.MarkFlagRequired("size"); err != nil {
		panic(err)
	}
	return cmd
}

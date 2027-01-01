package volume

import (
	"fmt"

	"connectrpc.com/connect/v2"
	"github.com/spf13/cobra"

	"github.com/team-loco/loco/cmd/loco/cmdutil"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
)

func newCreateCmd() *cobra.Command {
	var region, size, fromBackup string
	cmd := &cobra.Command{
		Use:   "create <volume>",
		Short: "Create a volume in one environment",
		Long: `Create a volume in one environment. Its region cannot be changed later, and its size can only grow;
loco region list shows the regions.

A name is taken once in a workspace. To add a volume that exists in one environment to another, declare
it in loco.yaml and run loco infra apply --env <environment> --confirm-import. Each environment has its
own files.

--from-backup fills the new volume with the files of a backup; loco volume backups <volume> lists them.
The old volume stays as it is. The new one takes its region and its size, and --size can make it larger.

--env or LOCO_ENV names the environment; a workspace with a single environment uses it.`,
		Example: `  loco volume create pgdata --region us-ca-1 --size 10Gi
  loco volume create pgdata --region us-ca-1 --size 10Gi --env staging
  loco volume create pgdata-restored --from-backup pgdata/3f9a1c2b7d40`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			spec := &deploymentv1.VolumeSpec{Region: region}
			if size != "" {
				var err error
				if spec.SizeGib, err = parseSize(size); err != nil {
					return err
				}
			}
			if fromBackup != "" {
				if err := restoreInto(cmd, spec, fromBackup); err != nil {
					return err
				}
			}
			t, err := resolveEnvironment(cmd)
			if err != nil {
				return err
			}
			environment := t.Environment.GetSlug()
			resp, err := t.Clients.Resource.CreateResource(cmd.Context(), &resourcev1.CreateResourceRequest{
				WorkspaceId:   t.WorkspaceID,
				EnvironmentId: t.Environment.GetId(),
				Name:          name,
				Slug:          &name,
				Type:          resourcev1.ResourceType_RESOURCE_TYPE_VOLUME,
				Spec:          &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Volume{Volume: spec}},
			})
			if connect.CodeOf(err) == connect.CodeAlreadyExists {
				return fmt.Errorf("create volume %s: %w; if it is a volume in another environment, declare it in "+
					"loco.yaml and run loco infra apply --env %s --confirm-import to add it to this one",
					name, err, environment)
			}
			if err != nil {
				return fmt.Errorf("create volume %s: %w", name, err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(),
				"Created volume %s of %s in %s, region %s. loco resource status %s shows when it is ready.\n",
				name, cmdutil.VolumeSizeLabel(spec), environment, spec.GetRegion(), name)
			return err
		},
	}
	addTargetFlags(cmd)
	cmd.Flags().StringVar(&region, "region", "",
		"Region that stores the volume's files (required without --from-backup)")
	cmd.Flags().StringVar(&size, "size", "",
		"Size in whole gibibytes, such as 10Gi (required without --from-backup)")
	cmd.Flags().StringVar(&fromBackup, "from-backup", "",
		"Backup to fill the volume with, as loco volume backups lists it, such as pgdata/3f9a1c2b7d40")
	cmd.MarkFlagsOneRequired("region", "from-backup")
	cmd.MarkFlagsOneRequired("size", "from-backup")
	return cmd
}

func addSizeFlag(cmd *cobra.Command, size *string, usage string) {
	const flag = "size"
	cmd.Flags().StringVar(size, flag, "", usage)
	if err := cmd.MarkFlagRequired(flag); err != nil {
		panic(err)
	}
}

func parseSize(size string) (int32, error) {
	sizeGiB, err := locofile.ParseVolumeSize(size)
	if err != nil {
		return 0, fmt.Errorf("invalid --size %q: %w", size, err)
	}
	return sizeGiB, nil
}

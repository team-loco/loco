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
	var region, size string
	cmd := &cobra.Command{
		Use:   "create <volume>",
		Short: "Create a volume in one environment",
		Long: `Create a volume in one environment. Its region cannot be changed later, and its size
cannot get smaller than its disk; loco region list shows the regions.

A name is taken once in a workspace. To add a volume that exists in one environment to another, declare
it in loco.yaml and run loco infra apply --env <environment> --confirm-import. Each environment has its
own files.

--env or LOCO_ENV names the environment; a workspace with a single environment uses it.`,
		Example: `  loco volume create pgdata --region us-ca-1 --size 10Gi
  loco volume create pgdata --region us-ca-1 --size 10Gi --env staging`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			sizeGiB, err := parseSize(size)
			if err != nil {
				return err
			}
			t, err := resolveEnvironment(cmd)
			if err != nil {
				return err
			}
			environment := t.Environment.GetSlug()
			spec := &deploymentv1.VolumeSpec{Region: region, SizeGib: sizeGiB}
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
				name, cmdutil.VolumeSizeLabel(spec), environment, region, name)
			return err
		},
	}
	addTargetFlags(cmd)
	cmd.Flags().StringVar(&region, "region", "", "Region that stores the volume's files (required)")
	addSizeFlag(cmd, &size, "Size in whole gibibytes, such as 10Gi (required)")
	if err := cmd.MarkFlagRequired("region"); err != nil {
		panic(err)
	}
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

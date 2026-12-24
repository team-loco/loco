package bucket

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func newCreateCmd() *cobra.Command {
	var region string
	cmd := &cobra.Command{
		Use:   "create <bucket>",
		Short: "Create a bucket in one environment",
		Long: `Create a bucket in one environment. Its objects are stored in the region --region names, which
cannot be changed later; loco region list shows the regions.

--env or LOCO_ENV names the environment; a workspace with a single environment uses it.`,
		Example: `  loco bucket create uploads --region us-ca-1
  loco bucket create uploads --region us-ca-1 --env staging`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			name := args[0]
			t, err := cmdutil.ResolveTarget(ctx, cmd)
			if err != nil {
				return err
			}
			if t, err = t.WithEnvironment(ctx, cmd, false); err != nil {
				return err
			}
			resp, err := t.Clients.Resource.CreateResource(ctx, &resourcev1.CreateResourceRequest{
				WorkspaceId:   t.WorkspaceID,
				EnvironmentId: t.Environment.GetId(),
				Name:          name,
				Slug:          &name,
				Type:          resourcev1.ResourceType_RESOURCE_TYPE_BUCKET,
				Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Bucket{
					Bucket: &deploymentv1.BucketSpec{Region: region},
				}},
			})
			if err != nil {
				return fmt.Errorf("create bucket %s: %w", name, err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(),
				"Created bucket %s in %s, region %s. loco resource status %s shows when it is ready.\n",
				name, t.Environment.GetSlug(), region, name)
			return err
		},
	}
	addTargetFlags(cmd)
	cmd.Flags().StringVar(&region, "region", "", "Region that stores the bucket's objects (required)")
	if err := cmd.MarkFlagRequired("region"); err != nil {
		panic(err)
	}
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

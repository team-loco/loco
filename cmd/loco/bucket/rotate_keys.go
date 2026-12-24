package bucket

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func newRotateKeysCmd() *cobra.Command {
	var revokeOld bool
	cmd := &cobra.Command{
		Use:   "rotate-keys <bucket>",
		Short: "Replace a bucket's keys in one environment",
		Long: `Make a new access key and secret key for a bucket in one environment.

The keys a rotation replaces keep working for 24 hours, then stop. Services and jobs that read the
bucket's keys through ${{ <bucket>.S3_ACCESS_KEY_ID }} and ${{ <bucket>.S3_SECRET_ACCESS_KEY }} get
the new keys on their next deploy; deploy them within that day. A bucket keeps one replaced pair,
so a rotation within those 24 hours is refused unless --revoke-old is set.

--revoke-old is for keys that leaked: the keys in use now, and any pair an earlier rotation
replaced, stop working immediately. Services and jobs using this bucket fail until they redeploy
with the new keys. --env or LOCO_ENV names the environment; a workspace with a single environment uses it.

Examples:
  loco bucket rotate-keys uploads --env production
  loco bucket rotate-keys uploads --env production --revoke-old --yes`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			name := args[0]
			t, err := resolveBucket(cmd, name)
			if err != nil {
				return err
			}
			environment := t.Environment.GetSlug()
			if !revokeOld {
				if err = refuseInsideGrace(ctx, t, name); err != nil {
					return err
				}
			}
			question := fmt.Sprintf(
				"Rotate the keys of bucket %s in %s? The current keys keep working for 24 hours; "+
					"services and jobs that use them get the new keys on their next deploy.",
				name, environment,
			)
			if revokeOld {
				question = fmt.Sprintf(
					"Rotate the keys of bucket %s in %s and revoke the old keys? The keys in use now stop "+
						"working immediately. Services and jobs using this bucket fail until they redeploy "+
						"with the new keys.",
					name, environment,
				)
			}
			if confirmed, confirmErr := cmdutil.Confirm(cmd, question); !confirmed {
				return confirmErr
			}
			if _, err = t.Clients.Resource.RotateBucketKeys(ctx, &resourcev1.RotateBucketKeysRequest{
				ResourceId: t.bucket.GetId(), EnvironmentId: t.Environment.GetId(), RevokePrevious: revokeOld,
			}); err != nil {
				return fmt.Errorf("rotate the keys of %s: %w", name, err)
			}
			if revokeOld {
				fmt.Fprintf(cmd.OutOrStdout(),
					"Rotated the keys of %s in %s. The old keys stopped working; services and jobs using "+
						"this bucket fail until they redeploy with the new keys.\n",
					name, environment)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(),
				"Rotated the keys of %s in %s. The old keys stop working in 24 hours; "+
					"deploy the services and jobs that use them before then.\n",
				name, environment)
			return nil
		},
	}
	addTargetFlags(cmd)
	cmd.Flags().BoolP("yes", "y", false, "Rotate without asking for confirmation")
	cmd.Flags().BoolVar(&revokeOld, "revoke-old", false,
		"Stop the keys in use now immediately instead of in 24 hours, for keys that leaked")
	return cmd
}

// refuseInsideGrace fails while the keys the bucket's last rotation replaced still work, before
// the prompt; the API refuses that rotation too.
func refuseInsideGrace(ctx context.Context, t bucketTarget, name string) error {
	outputs, err := t.Clients.Resource.ListResourceOutputs(ctx, &resourcev1.ListResourceOutputsRequest{
		EnvironmentId: t.Environment.GetId(), ResourceId: t.bucket.GetId(),
	})
	if err != nil {
		return fmt.Errorf("read the keys of %s: %w", name, err)
	}
	for _, listed := range outputs.GetResources() {
		if expiry := listed.GetPreviousKeysExpireAt(); expiry != nil {
			return fmt.Errorf(
				"the keys the last rotation of %s replaced still work until %s; rotate after then, "+
					"or pass --revoke-old to stop them and the current keys now",
				name, expiry.AsTime().UTC().Format(time.RFC3339))
		}
	}
	return nil
}

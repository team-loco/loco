package bucket

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func newDeleteCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "delete <bucket> <object>",
		Short: "Delete one object from a bucket",
		Long: `Delete one object from a bucket. It cannot be recovered.

--env or LOCO_ENV names the environment; a workspace with a single environment uses it.`,
		Example: `  loco bucket delete uploads photos/cat.png
  loco bucket delete uploads photos/cat.png --yes`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				return fmt.Errorf(
					"name the object to delete; loco resource destroy %s deletes the bucket itself", args[0],
				)
			}
			return cobra.ExactArgs(2)(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			name, key := args[0], args[1]
			t, err := resolveBucket(cmd, name)
			if err != nil {
				return err
			}
			// Deleting a key the bucket does not hold succeeds, so a mistyped one is caught here.
			if _, err = t.objectURL(cmd, key, nil); err != nil {
				return fmt.Errorf("delete %s from %s: %w", printable(key), name, err)
			}
			environment := t.Environment.GetSlug()
			confirmed, err := cmdutil.Confirm(cmd, fmt.Sprintf(
				"Delete %s from bucket %s in %s? It cannot be recovered.", printable(key), name, environment,
			))
			if err != nil || !confirmed {
				return err
			}
			resp, err := t.Clients.Resource.DeleteBucketObject(cmd.Context(), &resourcev1.DeleteBucketObjectRequest{
				ResourceId: t.bucket.GetId(), EnvironmentId: t.Environment.GetId(), Key: key,
			})
			if err != nil {
				return fmt.Errorf("delete %s from %s: %w", printable(key), name, err)
			}
			if cmdutil.JSONOutput(cmd) {
				return cmdutil.WriteJSON(cmd.OutOrStdout(), resp)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Deleted %s from %s in %s.\n", printable(key), name, environment)
			return err
		},
	}
	addTargetFlags(cmd)
	cmd.Flags().BoolP("yes", "y", false, "Delete without asking for confirmation")
	cmdutil.AddOutputFlag(cmd)
	return cmd
}

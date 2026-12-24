// Package bucket holds the loco bucket commands.
package bucket

import (
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"google.golang.org/protobuf/types/known/durationpb"
)

// BuildBucketCmd creates the "bucket" parent command.
func BuildBucketCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "bucket",
		Short: "Create buckets and work with the objects in them",
		Long: `Create buckets and list, upload, download, link and delete the objects in them.

The commands that work on every resource also work on a bucket:
  loco resource list --type bucket    the workspace's buckets
  loco resource status <bucket>       state, region, address and expiry rules
  loco resource outputs <bucket>      the endpoint and keys an S3 client connects with
  loco resource logs <bucket>         the requests the bucket answered
  loco resource destroy <bucket>      delete the bucket and every object in it`,
	}
	cmd.AddCommand(
		newCreateCmd(),
		newListCmd(),
		newUploadCmd(),
		newDownloadCmd(),
		newLinkCmd(),
		newDeleteCmd(),
		newRotateKeysCmd(),
	)
	return cmd
}

// bucketTarget is a bucket in one environment.
type bucketTarget struct {
	cmdutil.Target
	bucket *resourcev1.Resource
}

func addTargetFlags(cmd *cobra.Command) {
	cmdutil.AddWorkspaceFlags(cmd)
	cmdutil.AddEnvironmentFlag(cmd)
}

// resolveEnvironment finds the workspace and environment the command's flags select.
func resolveEnvironment(cmd *cobra.Command) (cmdutil.Target, error) {
	t, err := cmdutil.ResolveTarget(cmd.Context(), cmd)
	if err != nil {
		return cmdutil.Target{}, err
	}
	return t.WithEnvironment(cmd.Context(), cmd, false)
}

// resolveBucket finds the bucket called name and the environment the command's flags select.
func resolveBucket(cmd *cobra.Command, name string) (bucketTarget, error) {
	t, err := resolveEnvironment(cmd)
	if err != nil {
		return bucketTarget{}, err
	}
	bucket, err := t.Bucket(cmd.Context(), name)
	if err != nil {
		return bucketTarget{}, err
	}
	return bucketTarget{Target: t, bucket: bucket}, nil
}

// objectURL asks the API for a signed URL that downloads key for lifetime, or for the API's default when nil.
func (t bucketTarget) objectURL(
	cmd *cobra.Command,
	key string,
	lifetime *durationpb.Duration,
) (*resourcev1.GetBucketObjectURLResponse, error) {
	return t.Clients.Resource.GetBucketObjectURL(cmd.Context(), &resourcev1.GetBucketObjectURLRequest{
		ResourceId: t.bucket.GetId(), EnvironmentId: t.Environment.GetId(), Key: key, Lifetime: lifetime,
	})
}

// printable returns key, quoted when it holds characters that could move the cursor or break a table.
func printable(key string) string {
	if strings.ContainsFunc(key, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return strconv.Quote(key)
	}
	return key
}

package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/team-loco/loco/controller/internal/rustfs"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// errBucketTaken is a bucket name whose bucket belongs to another resource.
var errBucketTaken = errors.New("the bucket name holds another resource's bucket")

// S3 error codes of a bucket, and of a group or user, that does not exist.
const (
	codeNoSuchBucket   = "NoSuchBucket"
	codeNoSuchResource = "NoSuchResource"
)

// bucketPolicy names the bucket's canned policy and the group of its users. A bucket belongs to
// one resource, so one bucket never touches another's.
func bucketPolicy(bucket string) string {
	return "bucket-" + bucket
}

// pausedPolicy names the bucket's policy without writes. Bucket names hold no dot, so it never
// names another bucket's policy.
func pausedPolicy(bucket string) string {
	return bucketPolicy(bucket) + ".readonly"
}

// syncBucket makes the pool hold the bucket with the spec's rules and no quota, and give exactly
// the live key pairs access to it, with writes unless writes pauses them. It returns whether the
// keys' writes are paused; unknown writes keep the policy the group holds. It reads and changes only
// what this bucket owns: its bucket, its policies, its group and that group's members.
func syncBucket(
	ctx context.Context,
	store *rustfs.Client,
	owner string,
	spec *locov1alpha1.BucketSpec,
	pairs []bucketKeyPair,
	writes bucketWrites,
) (bool, error) {
	bucket := spec.BucketName
	group := bucketPolicy(bucket)
	if err := claimBucket(ctx, store, bucket, owner); err != nil {
		return false, err
	}
	if err := store.SetLifecycle(ctx, bucket, spec.ExpiryRules); err != nil {
		return false, fmt.Errorf("set expiry rules: %w", err)
	}
	if err := store.PutPolicy(ctx, bucketPolicy(bucket), bucket, true); err != nil {
		return false, fmt.Errorf("store the bucket policy: %w", err)
	}
	if err := store.PutPolicy(ctx, pausedPolicy(bucket), bucket, false); err != nil {
		return false, fmt.Errorf("store the bucket's paused policy: %w", err)
	}
	live := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		if err := store.PutUser(ctx, pair.accessKeyID, pair.secretAccessKey); err != nil {
			return false, fmt.Errorf("add application keys: %w", err)
		}
		live = append(live, pair.accessKeyID)
	}
	if len(live) > 0 {
		if err := store.AddGroupMembers(ctx, group, live); err != nil {
			return false, fmt.Errorf("group application keys: %w", err)
		}
	}
	current, err := store.Group(ctx, group)
	if err != nil {
		return false, fmt.Errorf("read the key group: %w", err)
	}
	// A bucket without keys reports the decision too, and gets its group with that policy once keys arrive.
	paused := writes.paused(current.Policy, bucket)
	policy := bucketPolicy(bucket)
	if paused {
		policy = pausedPolicy(bucket)
	}
	if len(live) > 0 && current.Policy != policy {
		if err := store.SetGroupPolicy(ctx, group, policy); err != nil {
			return false, fmt.Errorf("grant application keys: %w", err)
		}
	}
	return paused, revokeMembers(ctx, store, current.Members, live)
}

// claimBucket creates the bucket tagged with its owner, or checks that an existing one is the
// owner's. An untagged bucket is one whose creator stopped before tagging it; it is claimed only
// while it holds no objects.
func claimBucket(ctx context.Context, store *rustfs.Client, bucket, owner string) error {
	created, err := store.CreateBucket(ctx, bucket)
	if err != nil {
		return fmt.Errorf("create bucket: %w", err)
	}
	if !created {
		if _, err = checkOwner(ctx, store, bucket, owner); err != nil {
			return err
		}
	}
	if err = store.SetBucketOwner(ctx, bucket, owner); err != nil {
		return fmt.Errorf("tag the bucket's owner: %w", err)
	}
	// Two claims of one untagged bucket can both tag it; the tag left standing names the winner.
	current, err := store.BucketOwner(ctx, bucket)
	if err != nil {
		return fmt.Errorf("read the bucket's owner: %w", err)
	}
	if current != owner {
		return errBucketTaken
	}
	return nil
}

// removeBucket revokes the users of keys, which may have missed the group, then removes the
// owner's group, policies and bucket with everything in it. The bucket goes last: while it stands, its
// owner tag shows the group and policies are the owner's, and once it is gone a bucket of that name,
// with its own group and policies, may already belong to someone else. A bucket of another owner
// stays whole.
func removeBucket(ctx context.Context, store *rustfs.Client, owner, bucket string, keys []string) error {
	for _, key := range keys {
		if err := store.RemoveUser(ctx, key); err != nil {
			return fmt.Errorf("revoke application keys: %w", err)
		}
	}
	exists, err := checkOwner(ctx, store, bucket, owner)
	if err != nil || !exists {
		return err
	}
	group := bucketPolicy(bucket)
	current, err := store.Group(ctx, group)
	if err != nil {
		return fmt.Errorf("read the key group: %w", err)
	}
	if err := revokeMembers(ctx, store, current.Members, nil); err != nil {
		return err
	}
	if err := store.RemoveGroup(ctx, group); err != nil {
		return fmt.Errorf("remove the key group: %w", err)
	}
	for _, policy := range []string{bucketPolicy(bucket), pausedPolicy(bucket)} {
		if err := store.RemovePolicy(ctx, policy); err != nil {
			return fmt.Errorf("remove the bucket policy: %w", err)
		}
	}
	if err := store.DeleteBucket(ctx, bucket); err != nil {
		return fmt.Errorf("delete bucket: %w", err)
	}
	return nil
}

// checkOwner reports whether the bucket exists, and refuses one tagged for another owner or
// untagged and holding objects.
func checkOwner(ctx context.Context, store *rustfs.Client, bucket, owner string) (bool, error) {
	current, err := store.BucketOwner(ctx, bucket)
	if refused, ok := errors.AsType[*rustfs.Error](err); ok && refused.Code == codeNoSuchBucket {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the bucket's owner: %w", err)
	}
	if current != "" {
		if current != owner {
			return true, errBucketTaken
		}
		return true, nil
	}
	empty, err := store.BucketEmpty(ctx, bucket)
	if err != nil {
		return true, fmt.Errorf("read the bucket's objects: %w", err)
	}
	if !empty {
		return true, errBucketTaken
	}
	return true, nil
}

// revokeMembers removes every user of members whose access key keep does not hold.
func revokeMembers(ctx context.Context, store *rustfs.Client, members, keep []string) error {
	for _, member := range members {
		if slices.Contains(keep, member) {
			continue
		}
		if err := store.RemoveUser(ctx, member); err != nil {
			return fmt.Errorf("revoke application keys: %w", err)
		}
	}
	return nil
}

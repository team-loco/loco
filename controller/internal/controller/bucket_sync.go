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

// codeNoSuchBucket is the S3 error code of a bucket that does not exist.
const codeNoSuchBucket = "NoSuchBucket"

// bucketPolicy names the bucket's canned policy and the group of its users. A bucket belongs to
// one resource, so one bucket never touches another's.
func bucketPolicy(bucket string) string {
	return "bucket-" + bucket
}

// syncBucket makes the pool hold the bucket with the spec's quota and rules, and give exactly the
// live key pairs access to it. It reads and changes only what this bucket owns: its bucket, its
// policy, its group and that group's members.
func syncBucket(
	ctx context.Context,
	store *rustfs.Client,
	owner string,
	spec *locov1alpha1.BucketSpec,
	pairs []bucketKeyPair,
) error {
	bucket := spec.BucketName
	policy := bucketPolicy(bucket)
	if err := claimBucket(ctx, store, bucket, owner); err != nil {
		return err
	}
	if err := store.SetQuota(ctx, bucket, spec.QuotaBytes); err != nil {
		return fmt.Errorf("set quota: %w", err)
	}
	if err := store.SetLifecycle(ctx, bucket, spec.ExpiryRules); err != nil {
		return fmt.Errorf("set expiry rules: %w", err)
	}
	if err := store.PutPolicy(ctx, policy, bucket); err != nil {
		return fmt.Errorf("store the bucket policy: %w", err)
	}
	live := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		if err := store.PutUser(ctx, pair.accessKeyID, pair.secretAccessKey); err != nil {
			return fmt.Errorf("add application keys: %w", err)
		}
		live = append(live, pair.accessKeyID)
	}
	if len(live) > 0 {
		if err := store.AddGroupMembers(ctx, policy, live); err != nil {
			return fmt.Errorf("group application keys: %w", err)
		}
		if err := store.AttachGroupPolicy(ctx, policy, policy); err != nil {
			return fmt.Errorf("grant application keys: %w", err)
		}
	}
	return revokeMembers(ctx, store, policy, live)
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
		if err := checkOwner(ctx, store, bucket, owner); err != nil {
			return err
		}
	}
	if err := store.SetBucketOwner(ctx, bucket, owner); err != nil {
		return fmt.Errorf("tag the bucket's owner: %w", err)
	}
	return nil
}

// removeBucket deletes the owner's bucket with everything in it, then its users, group and policy,
// and the users of keys, which may have missed the group. A bucket of another owner stays whole.
func removeBucket(ctx context.Context, store *rustfs.Client, owner, bucket string, keys []string) error {
	policy := bucketPolicy(bucket)
	if err := checkOwner(ctx, store, bucket, owner); err != nil {
		return err
	}
	if err := store.DeleteBucket(ctx, bucket); err != nil {
		return fmt.Errorf("delete bucket: %w", err)
	}
	if err := revokeMembers(ctx, store, policy, nil); err != nil {
		return err
	}
	for _, key := range keys {
		if err := store.RemoveUser(ctx, key); err != nil {
			return fmt.Errorf("revoke application keys: %w", err)
		}
	}
	if err := store.RemoveGroup(ctx, policy); err != nil {
		return fmt.Errorf("remove the key group: %w", err)
	}
	if err := store.RemovePolicy(ctx, policy); err != nil {
		return fmt.Errorf("remove the bucket policy: %w", err)
	}
	return nil
}

// checkOwner refuses a bucket tagged for another owner, or untagged and holding objects; a missing
// bucket is the owner's, already deleted.
func checkOwner(ctx context.Context, store *rustfs.Client, bucket, owner string) error {
	current, err := store.BucketOwner(ctx, bucket)
	if refused, ok := errors.AsType[*rustfs.Error](err); ok && refused.Code == codeNoSuchBucket {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the bucket's owner: %w", err)
	}
	if current != "" {
		if current != owner {
			return errBucketTaken
		}
		return nil
	}
	empty, err := store.BucketEmpty(ctx, bucket)
	if err != nil {
		return fmt.Errorf("read the bucket's objects: %w", err)
	}
	if !empty {
		return errBucketTaken
	}
	return nil
}

// revokeMembers removes every user of group whose access key keep does not hold.
func revokeMembers(ctx context.Context, store *rustfs.Client, group string, keep []string) error {
	members, err := store.GroupMembers(ctx, group)
	if err != nil {
		return fmt.Errorf("list application keys: %w", err)
	}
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

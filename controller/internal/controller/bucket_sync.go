package controller

import (
	"context"
	"fmt"

	"github.com/team-loco/loco/controller/internal/rustfs"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// bucketPolicy names the bucket's canned policy and the group of its users. Bucket names are unique
// in the pool, so one bucket never touches another's.
func bucketPolicy(bucket string) string {
	return "bucket-" + bucket
}

// syncBucket makes the pool hold the bucket with the spec's quota and rules, and give exactly the
// live key pairs access to it. It reads and changes only what this bucket owns: its bucket, its
// policy, its group and that group's members.
func syncBucket(
	ctx context.Context,
	store *rustfs.Client,
	spec *locov1alpha1.BucketSpec,
	pairs []bucketKeyPair,
) error {
	bucket := spec.BucketName
	policy := bucketPolicy(bucket)
	if err := store.CreateBucket(ctx, bucket); err != nil {
		return fmt.Errorf("create bucket: %w", err)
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
	members, err := store.GroupMembers(ctx, policy)
	if err != nil {
		return fmt.Errorf("list application keys: %w", err)
	}
	for _, member := range members {
		if isLive(member, pairs) {
			continue
		}
		if err := store.RemoveUser(ctx, member); err != nil {
			return fmt.Errorf("revoke old application keys: %w", err)
		}
	}
	return nil
}

// removeBucket deletes the bucket with everything in it, then its users, group and policy.
func removeBucket(ctx context.Context, store *rustfs.Client, bucket string) error {
	policy := bucketPolicy(bucket)
	if err := store.DeleteBucket(ctx, bucket); err != nil {
		return fmt.Errorf("delete bucket: %w", err)
	}
	members, err := store.GroupMembers(ctx, policy)
	if err != nil {
		return fmt.Errorf("list application keys: %w", err)
	}
	for _, member := range members {
		if err := store.RemoveUser(ctx, member); err != nil {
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

func isLive(accessKey string, pairs []bucketKeyPair) bool {
	for _, pair := range pairs {
		if pair.accessKeyID == accessKey {
			return true
		}
	}
	return false
}

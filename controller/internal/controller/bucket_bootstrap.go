package controller

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/team-loco/loco/controller/internal/rustfs"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// bucketPolicy is the canned policy every application user of a server holds.
const bucketPolicy = "application"

// bootstrapBucket makes the server hold the bucket, one user per live key pair and the spec's expiry
// rules, and nothing else; it returns when the next key pair expires, zero when none does.
func bootstrapBucket(
	ctx context.Context,
	server *rustfs.Client,
	spec *locov1alpha1.BucketSpec,
	pairs []locov1alpha1.BucketKeyPair,
) (time.Time, error) {
	if err := server.CreateBucket(ctx, spec.BucketName); err != nil {
		return time.Time{}, fmt.Errorf("create bucket: %w", err)
	}
	if err := server.PutObjectPolicy(ctx, bucketPolicy, spec.BucketName); err != nil {
		return time.Time{}, fmt.Errorf("store the application policy: %w", err)
	}
	users, err := server.ListUsers(ctx)
	if err != nil {
		return time.Time{}, fmt.Errorf("list users: %w", err)
	}
	var expiry time.Time
	for _, pair := range pairs {
		if err := server.PutUser(ctx, pair.AccessKeyID, pair.SecretAccessKey); err != nil {
			return time.Time{}, fmt.Errorf("add application keys: %w", err)
		}
		if err := server.AttachPolicy(ctx, bucketPolicy, pair.AccessKeyID); err != nil {
			return time.Time{}, fmt.Errorf("grant application keys: %w", err)
		}
		delete(users, pair.AccessKeyID)
		if !pair.ExpiresAt.IsZero() && (expiry.IsZero() || pair.ExpiresAt.Before(expiry)) {
			expiry = pair.ExpiresAt
		}
	}
	for accessKey := range users {
		err := server.RemoveUser(ctx, accessKey)
		if refused, ok := errors.AsType[*rustfs.Error](err); ok && refused.Status == http.StatusNotFound {
			continue
		}
		if err != nil {
			return time.Time{}, fmt.Errorf("revoke old application keys: %w", err)
		}
	}
	rules := make([]rustfs.ExpiryRule, 0, len(spec.ExpiryRules))
	for _, rule := range spec.ExpiryRules {
		rules = append(rules, rustfs.ExpiryRule{Prefix: rule.Prefix, Days: rule.Days})
	}
	if err := server.SetLifecycle(ctx, spec.BucketName, rules); err != nil {
		return time.Time{}, fmt.Errorf("set expiry rules: %w", err)
	}
	return expiry, nil
}

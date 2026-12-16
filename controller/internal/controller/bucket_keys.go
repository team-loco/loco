package controller

import (
	"errors"
	"fmt"
	"time"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var (
	errBucketKeysMissing = errors.New(
		locov1alpha1.BucketAccessKeyID + " and " + locov1alpha1.BucketSecretAccessKey + " must be set",
	)
	errBucketPreviousKeys = errors.New(
		locov1alpha1.BucketPreviousAccessKeyID + ", " + locov1alpha1.BucketPreviousSecretAccessKey + " and " +
			locov1alpha1.BucketPreviousKeysExpireAt + " must be set together",
	)
)

// bucketKeys are the key pairs of a bucket's env Secret that work now, and when the previous pair
// stops working; zero when the Secret holds none.
type bucketKeys struct {
	pairs          []bucketKeyPair
	previousExpiry time.Time
}

type bucketKeyPair struct {
	accessKeyID     string
	secretAccessKey string
}

// parseBucketKeys reads a bucket's env Secret: the current pair always works, the previous one
// until its expiry.
func parseBucketKeys(data map[string][]byte, now time.Time) (bucketKeys, error) {
	current := bucketKeyPair{
		accessKeyID:     string(data[locov1alpha1.BucketAccessKeyID]),
		secretAccessKey: string(data[locov1alpha1.BucketSecretAccessKey]),
	}
	if current.accessKeyID == "" || current.secretAccessKey == "" {
		return bucketKeys{}, errBucketKeysMissing
	}
	keys := bucketKeys{pairs: []bucketKeyPair{current}}
	previousNames := []string{
		locov1alpha1.BucketPreviousAccessKeyID,
		locov1alpha1.BucketPreviousSecretAccessKey,
		locov1alpha1.BucketPreviousKeysExpireAt,
	}
	set := 0
	for _, name := range previousNames {
		if len(data[name]) > 0 {
			set++
		}
	}
	if set == 0 {
		return keys, nil
	}
	if set != len(previousNames) {
		return bucketKeys{}, errBucketPreviousKeys
	}
	expiry, err := time.Parse(time.RFC3339, string(data[locov1alpha1.BucketPreviousKeysExpireAt]))
	if err != nil {
		return bucketKeys{}, fmt.Errorf("%s: %w", locov1alpha1.BucketPreviousKeysExpireAt, err)
	}
	keys.previousExpiry = expiry
	if now.Before(expiry) {
		keys.pairs = append(keys.pairs, bucketKeyPair{
			accessKeyID:     string(data[locov1alpha1.BucketPreviousAccessKeyID]),
			secretAccessKey: string(data[locov1alpha1.BucketPreviousSecretAccessKey]),
		})
	}
	return keys, nil
}

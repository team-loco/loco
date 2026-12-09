package v1alpha1

import (
	"errors"
	"fmt"
	"time"
)

// Keys of a bucket Placement's env Secret. The current pair always works; the previous pair,
// when present, works until its expiry, an RFC 3339 time.
const (
	BucketAccessKeyID             = "S3_ACCESS_KEY_ID"
	BucketSecretAccessKey         = "S3_SECRET_ACCESS_KEY"
	BucketPreviousAccessKeyID     = "S3_PREVIOUS_ACCESS_KEY_ID"
	BucketPreviousSecretAccessKey = "S3_PREVIOUS_SECRET_ACCESS_KEY" //nolint:gosec // The name of a key, not a key.
	BucketPreviousKeysExpireAt    = "S3_PREVIOUS_KEYS_EXPIRE_AT"
)

var (
	errBucketKeysMissing  = errors.New(BucketAccessKeyID + " and " + BucketSecretAccessKey + " must be set")
	errBucketPreviousKeys = errors.New(
		BucketPreviousAccessKeyID + ", " + BucketPreviousSecretAccessKey + " and " + BucketPreviousKeysExpireAt +
			" must be set together",
	)
)

// BucketKeyPair is one application key pair; a zero ExpiresAt never expires.
// +kubebuilder:object:generate=false
type BucketKeyPair struct {
	AccessKeyID     string
	SecretAccessKey string
	ExpiresAt       time.Time
}

// BucketKeyPairs reads the key pairs an env Secret holds that still work at now.
func BucketKeyPairs(data map[string][]byte, now time.Time) ([]BucketKeyPair, error) {
	current := BucketKeyPair{
		AccessKeyID:     string(data[BucketAccessKeyID]),
		SecretAccessKey: string(data[BucketSecretAccessKey]),
	}
	if current.AccessKeyID == "" || current.SecretAccessKey == "" {
		return nil, errBucketKeysMissing
	}
	pairs := make([]BucketKeyPair, 0, 2) //nolint:mnd // The current pair and the previous one.
	pairs = append(pairs, current)
	previousKeys := []string{BucketPreviousAccessKeyID, BucketPreviousSecretAccessKey, BucketPreviousKeysExpireAt}
	set := 0
	for _, key := range previousKeys {
		if len(data[key]) > 0 {
			set++
		}
	}
	if set == 0 {
		return pairs, nil
	}
	if set != len(previousKeys) {
		return nil, errBucketPreviousKeys
	}
	expiresAt, err := time.Parse(time.RFC3339, string(data[BucketPreviousKeysExpireAt]))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", BucketPreviousKeysExpireAt, err)
	}
	if !now.Before(expiresAt) {
		return pairs, nil
	}
	return append(pairs, BucketKeyPair{
		AccessKeyID:     string(data[BucketPreviousAccessKeyID]),
		SecretAccessKey: string(data[BucketPreviousSecretAccessKey]),
		ExpiresAt:       expiresAt,
	}), nil
}

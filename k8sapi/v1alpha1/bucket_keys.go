package v1alpha1

// Keys of a bucket Placement's env Secret. The current pair always works; the previous pair,
// when present, works until S3_PREVIOUS_KEYS_EXPIRE_AT, an RFC 3339 time.
const (
	BucketAccessKeyID             = "S3_ACCESS_KEY_ID"
	BucketSecretAccessKey         = "S3_SECRET_ACCESS_KEY"
	BucketPreviousAccessKeyID     = "S3_PREVIOUS_ACCESS_KEY_ID"
	BucketPreviousSecretAccessKey = "S3_PREVIOUS_SECRET_ACCESS_KEY" //nolint:gosec // The name of a key, not a key.
	BucketPreviousKeysExpireAt    = "S3_PREVIOUS_KEYS_EXPIRE_AT"
)

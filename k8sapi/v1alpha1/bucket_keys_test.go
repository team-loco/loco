package v1alpha1

import (
	"testing"
	"time"
)

func TestBucketKeyPairsKeepThePreviousPairUntilItExpires(t *testing.T) {
	expiry := time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)
	data := map[string][]byte{
		BucketAccessKeyID:             []byte("current"),
		BucketSecretAccessKey:         []byte("current-secret"),
		BucketPreviousAccessKeyID:     []byte("previous"),
		BucketPreviousSecretAccessKey: []byte("previous-secret"),
		BucketPreviousKeysExpireAt:    []byte(expiry.Format(time.RFC3339)),
	}
	pairs, err := BucketKeyPairs(data, expiry.Add(-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	want := []BucketKeyPair{
		{AccessKeyID: "current", SecretAccessKey: "current-secret"},
		{AccessKeyID: "previous", SecretAccessKey: "previous-secret", ExpiresAt: expiry},
	}
	if len(pairs) != len(want) || pairs[0] != want[0] || !pairs[1].ExpiresAt.Equal(expiry) ||
		pairs[1].AccessKeyID != want[1].AccessKeyID || pairs[1].SecretAccessKey != want[1].SecretAccessKey {
		t.Fatalf("before expiry: pairs = %+v, want %+v", pairs, want)
	}
	pairs, err = BucketKeyPairs(data, expiry)
	if err != nil {
		t.Fatal(err)
	}
	if len(pairs) != 1 || pairs[0] != want[0] {
		t.Fatalf("at expiry: pairs = %+v, want only the current pair", pairs)
	}
}

func TestBucketKeyPairsRejectIncompleteSecrets(t *testing.T) {
	for name, data := range map[string]map[string][]byte{
		"no current secret": {BucketAccessKeyID: []byte("current")},
		"previous without expiry": {
			BucketAccessKeyID: []byte("current"), BucketSecretAccessKey: []byte("secret"),
			BucketPreviousAccessKeyID: []byte("previous"), BucketPreviousSecretAccessKey: []byte("secret"),
		},
		"unreadable expiry": {
			BucketAccessKeyID: []byte("current"), BucketSecretAccessKey: []byte("secret"),
			BucketPreviousAccessKeyID: []byte("previous"), BucketPreviousSecretAccessKey: []byte("secret"),
			BucketPreviousKeysExpireAt: []byte("tomorrow"),
		},
	} {
		if _, err := BucketKeyPairs(data, time.Now()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

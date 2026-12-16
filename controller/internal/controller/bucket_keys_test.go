package controller

import (
	"slices"
	"testing"
	"time"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

func TestBucketKeysKeepThePreviousPairUntilItExpires(t *testing.T) {
	expiry := time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)
	data := map[string][]byte{
		locov1alpha1.BucketAccessKeyID:             []byte(testCurrentKey),
		locov1alpha1.BucketSecretAccessKey:         []byte(testCurrentSecret),
		locov1alpha1.BucketPreviousAccessKeyID:     []byte(testPreviousKey),
		locov1alpha1.BucketPreviousSecretAccessKey: []byte(testPreviousSecret),
		locov1alpha1.BucketPreviousKeysExpireAt:    []byte(expiry.Format(time.RFC3339)),
	}
	current := bucketKeyPair{testCurrentKey, testCurrentSecret}
	previous := bucketKeyPair{testPreviousKey, testPreviousSecret}
	for _, check := range []struct {
		at   time.Time
		want []bucketKeyPair
	}{
		{expiry.Add(-time.Second), []bucketKeyPair{current, previous}},
		{expiry, []bucketKeyPair{current}},
	} {
		keys, err := parseBucketKeys(data, check.at)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(keys.pairs, check.want) || !keys.previousExpiry.Equal(expiry) {
			t.Errorf("at %v: keys = %+v, want pairs %+v expiring %v", check.at, keys, check.want, expiry)
		}
	}
}

func TestBucketKeysRejectIncompleteSecrets(t *testing.T) {
	for name, data := range map[string]map[string][]byte{
		"no current secret": {locov1alpha1.BucketAccessKeyID: []byte("current")},
		"previous without expiry": {
			locov1alpha1.BucketAccessKeyID: []byte("current"), locov1alpha1.BucketSecretAccessKey: []byte("secret"),
			locov1alpha1.BucketPreviousAccessKeyID:     []byte(testPreviousKey),
			locov1alpha1.BucketPreviousSecretAccessKey: []byte("secret"),
		},
		"unreadable expiry": {
			locov1alpha1.BucketAccessKeyID: []byte("current"), locov1alpha1.BucketSecretAccessKey: []byte("secret"),
			locov1alpha1.BucketPreviousAccessKeyID:     []byte(testPreviousKey),
			locov1alpha1.BucketPreviousSecretAccessKey: []byte("secret"),
			locov1alpha1.BucketPreviousKeysExpireAt:    []byte("tomorrow"),
		},
	} {
		if _, err := parseBucketKeys(data, time.Now()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

package controller

import (
	"slices"
	"strings"
	"testing"

	"github.com/team-loco/loco/controller/internal/rustfs"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	testOtherBucket    = "invoices"
	testOtherKey       = "invoices-key"
	testPreviousKey    = "previous"
	testCurrentSecret  = "current-secret"
	testPreviousSecret = "previous-secret"
)

func newTestStore(t *testing.T) (*fakeRustFS, *rustfs.Client) {
	t.Helper()
	fake, endpoint := newFakeRustFS(t)
	return fake, rustfs.New(endpoint, testRegion, fakeRootAccessKey, fakeRootSecretKey, bucketHTTP)
}

func TestSyncBucketSetsQuotaRulesPolicyAndLiveKeys(t *testing.T) {
	fake, store := newTestStore(t)
	spec := &locov1alpha1.BucketSpec{
		BucketName:  testBucketName,
		QuotaBytes:  1 << 30,
		ExpiryRules: []locov1alpha1.BucketExpiryRule{{Prefix: "", Days: 30}, {Prefix: "tmp/", Days: 1}},
	}
	pairs := []bucketKeyPair{{testCurrentKey, testCurrentSecret}, {testPreviousKey, testPreviousSecret}}

	if err := syncBucket(t.Context(), store, spec, pairs); err != nil {
		t.Fatalf("sync: %v", err)
	}
	state := fake.state()
	if got := state.buckets[testBucketName].quota; got != 1<<30 {
		t.Errorf("quota = %d, want %d", got, 1<<30)
	}
	lifecycle := state.buckets[testBucketName].lifecycle
	for _, rule := range []string{
		"<AbortIncompleteMultipartUpload><DaysAfterInitiation>1</DaysAfterInitiation></AbortIncompleteMultipartUpload>",
		"<Filter><Prefix></Prefix></Filter><Status>Enabled</Status><Expiration><Days>30</Days>",
		"<Filter><Prefix>tmp/</Prefix></Filter><Status>Enabled</Status><Expiration><Days>1</Days>",
	} {
		if !strings.Contains(lifecycle, rule) {
			t.Errorf("lifecycle %s lacks %s", lifecycle, rule)
		}
	}
	group := state.groups["bucket-uploads"]
	if !slices.Equal(group.members, []string{"current", "previous"}) || group.policy != "bucket-uploads" {
		t.Errorf("group = %+v, want both live keys under bucket-uploads", group)
	}
	if state.users["current"] != testCurrentSecret || state.users["previous"] != testPreviousSecret {
		t.Errorf("users = %v", state.users)
	}
	policy := state.policies["bucket-uploads"]
	for _, grant := range []string{`"arn:aws:s3:::uploads"`, `"arn:aws:s3:::uploads/*"`, `"s3:PutObject"`} {
		if !strings.Contains(policy, grant) {
			t.Errorf("policy %s lacks %s", policy, grant)
		}
	}
	if strings.Contains(policy, "s3:*") || strings.Contains(policy, "PutBucket") {
		t.Errorf("policy %s grants more than object access", policy)
	}
}

func TestSyncBucketRevokesOnlyItsOwnOldKeys(t *testing.T) {
	fake, store := newTestStore(t)
	other := &locov1alpha1.BucketSpec{BucketName: testOtherBucket, QuotaBytes: 1}
	if err := syncBucket(t.Context(), store, other, []bucketKeyPair{{testOtherKey, "other-secret"}}); err != nil {
		t.Fatalf("sync the other bucket: %v", err)
	}
	spec := &locov1alpha1.BucketSpec{BucketName: testBucketName, QuotaBytes: 1}
	rotating := []bucketKeyPair{{testCurrentKey, testCurrentSecret}, {testPreviousKey, testPreviousSecret}}
	if err := syncBucket(t.Context(), store, spec, rotating); err != nil {
		t.Fatalf("sync during the rotation: %v", err)
	}
	fake.takeCalls()

	if err := syncBucket(t.Context(), store, spec, rotating[:1]); err != nil {
		t.Fatalf("sync after the grace period: %v", err)
	}
	state := fake.state()
	if _, ok := state.users["previous"]; ok {
		t.Error("the expired previous key still works")
	}
	otherGroup := state.groups["bucket-invoices"].members
	if state.users[testOtherKey] != "other-secret" || !slices.Equal(otherGroup, []string{testOtherKey}) {
		t.Errorf("the other bucket's keys changed: users %v, groups %v", state.users, state.groups)
	}
	for _, call := range fake.takeCalls() {
		if strings.HasPrefix(call, "GET list-users") || strings.Contains(call, "groups") {
			t.Errorf("sync listed every tenant: %s", call)
		}
	}
}

func TestRemoveBucketDeletesItsDataKeysAndPolicyOnly(t *testing.T) {
	fake, store := newTestStore(t)
	for _, bucket := range []struct {
		spec *locov1alpha1.BucketSpec
		key  string
	}{
		{&locov1alpha1.BucketSpec{BucketName: testBucketName, QuotaBytes: 1}, "current"},
		{&locov1alpha1.BucketSpec{BucketName: testOtherBucket, QuotaBytes: 1}, testOtherKey},
	} {
		if err := syncBucket(t.Context(), store, bucket.spec, []bucketKeyPair{{bucket.key, "secret"}}); err != nil {
			t.Fatalf("sync %s: %v", bucket.spec.BucketName, err)
		}
	}

	for range 2 {
		if err := removeBucket(t.Context(), store, testBucketName); err != nil {
			t.Fatalf("remove: %v", err)
		}
	}
	state := fake.state()
	if _, ok := state.buckets[testBucketName]; ok {
		t.Error("bucket kept")
	}
	if _, ok := state.users["current"]; ok {
		t.Error("its keys still work")
	}
	if _, ok := state.groups["bucket-uploads"]; ok {
		t.Error("its group kept")
	}
	if _, ok := state.policies["bucket-uploads"]; ok {
		t.Error("its policy kept")
	}
	if _, ok := state.buckets[testOtherBucket]; !ok || state.users[testOtherKey] == "" ||
		state.policies["bucket-invoices"] == "" || len(state.groups["bucket-invoices"].members) != 1 {
		t.Errorf("the other bucket changed: %+v", state)
	}
}

func TestSyncBucketReportsOnlyTheStatusAndCode(t *testing.T) {
	fake, store := newTestStore(t)
	fake.setFailing("PUT set-bucket-quota", true)
	spec := &locov1alpha1.BucketSpec{BucketName: testBucketName, QuotaBytes: 1}
	err := syncBucket(t.Context(), store, spec, []bucketKeyPair{{testCurrentKey, testCurrentSecret}})
	if err == nil || err.Error() != "set quota: rustfs answered 503 SlowDown" {
		t.Fatalf("error = %v, want the step, status and code", err)
	}
}

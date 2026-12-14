package controller

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/team-loco/loco/controller/internal/rustfs"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	testOwner          = "resource-uploads"
	testOtherOwner     = "resource-invoices"
	testOtherBucket    = "invoices"
	testOtherKey       = "invoices-key"
	testPreviousKey    = "previous"
	testCurrentSecret  = "current-secret"
	testPreviousSecret = "previous-secret"
	testGroup          = "bucket-uploads"
)

func newTestStore(t *testing.T) (*fakeRustFS, *rustfs.Client) {
	t.Helper()
	fake, endpoint := newFakeRustFS(t)
	return fake, rustfs.New(endpoint, testRegion, fakeRootAccessKey, fakeRootSecretKey, NewObjectStoreHTTP())
}

func TestSyncBucketSetsRulesPoliciesAndLiveKeys(t *testing.T) {
	fake, store := newTestStore(t)
	spec := &locov1alpha1.BucketSpec{
		BucketName:  testBucketName,
		QuotaBytes:  1 << 30,
		ExpiryRules: []locov1alpha1.BucketExpiryRule{{Prefix: "", Days: 30}, {Prefix: "tmp/", Days: 1}},
	}
	pairs := []bucketKeyPair{{testCurrentKey, testCurrentSecret}, {testPreviousKey, testPreviousSecret}}

	if _, err := syncBucket(t.Context(), store, testOwner, spec, pairs, writesUnknown); err != nil {
		t.Fatalf("sync: %v", err)
	}
	state := fake.state()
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
	group := state.groups[testGroup]
	if !slices.Equal(group.members, []string{"current", "previous"}) || group.policy != testGroup {
		t.Errorf("group = %+v, want both live keys under bucket-uploads", group)
	}
	if state.users["current"] != testCurrentSecret || state.users["previous"] != testPreviousSecret {
		t.Errorf("users = %v", state.users)
	}
	policy := state.policies[testGroup]
	for _, grant := range []string{`"arn:aws:s3:::uploads"`, `"arn:aws:s3:::uploads/*"`, `"s3:PutObject"`} {
		if !strings.Contains(policy, grant) {
			t.Errorf("policy %s lacks %s", policy, grant)
		}
	}
	if strings.Contains(policy, "s3:*") || strings.Contains(policy, "PutBucket") {
		t.Errorf("policy %s grants more than object access", policy)
	}
	paused := state.policies[testGroup+".readonly"]
	for _, grant := range []string{`"arn:aws:s3:::uploads/*"`, `"s3:GetObject"`, `"s3:DeleteObject"`, `"s3:ListBucket"`} {
		if !strings.Contains(paused, grant) {
			t.Errorf("paused policy %s lacks %s", paused, grant)
		}
	}
	if strings.Contains(paused, "s3:PutObject") {
		t.Errorf("paused policy %s allows writes", paused)
	}
}

func TestSyncBucketPausesAndResumesWrites(t *testing.T) {
	fake, store := newTestStore(t)
	spec := &locov1alpha1.BucketSpec{BucketName: testBucketName, QuotaBytes: 1}
	keys := []bucketKeyPair{{testCurrentKey, testCurrentSecret}}
	for _, step := range []struct {
		writes     bucketWrites
		wantPaused bool
		wantPolicy string
	}{
		{writesPaused, true, testGroup + ".readonly"},
		{writesUnknown, true, testGroup + ".readonly"},
		{writesAllowed, false, testGroup},
		{writesUnknown, false, testGroup},
	} {
		paused, err := syncBucket(t.Context(), store, testOwner, spec, keys, step.writes)
		if err != nil {
			t.Fatalf("sync: %v", err)
		}
		if got := fake.state().groups[testGroup].policy; paused != step.wantPaused || got != step.wantPolicy {
			t.Errorf("writes %d: paused %t with policy %s, want %t with %s",
				step.writes, paused, got, step.wantPaused, step.wantPolicy)
		}
	}
}

func TestABucketWithoutKeysReportsItsPauseAndGrantsItToNewKeys(t *testing.T) {
	fake, store := newTestStore(t)
	spec := &locov1alpha1.BucketSpec{BucketName: testBucketName, QuotaBytes: 1}
	if paused, err := syncBucket(t.Context(), store, testOwner, spec, nil, writesPaused); err != nil || !paused {
		t.Fatalf("sync without keys: paused %t, %v; want paused", paused, err)
	}
	paused, err := setBucketWrites(t.Context(), store, testOwner, testBucketName, writesPaused)
	if err != nil || !paused {
		t.Fatalf("pause without keys: paused %t, %v; want paused", paused, err)
	}
	keys := []bucketKeyPair{{testCurrentKey, testCurrentSecret}}
	if _, err := syncBucket(t.Context(), store, testOwner, spec, keys, writesPaused); err != nil {
		t.Fatalf("sync with keys: %v", err)
	}
	if got := fake.state().groups[testGroup].policy; got != pausedPolicy(testBucketName) {
		t.Errorf("new keys hold %s, want %s", got, pausedPolicy(testBucketName))
	}
}

func TestSetBucketWritesRefusesAnotherResourcesBucket(t *testing.T) {
	fake, store := newTestStore(t)
	spec := &locov1alpha1.BucketSpec{BucketName: testBucketName, QuotaBytes: 1}
	keys := []bucketKeyPair{{testOtherKey, testCurrentSecret}}
	if _, err := syncBucket(t.Context(), store, testOtherOwner, spec, keys, writesAllowed); err != nil {
		t.Fatalf("sync the other resource's bucket: %v", err)
	}
	_, err := setBucketWrites(t.Context(), store, testOwner, testBucketName, writesPaused)
	if !errors.Is(err, errBucketTaken) {
		t.Errorf("error = %v, want errBucketTaken", err)
	}
	if got := fake.state().groups[testGroup].policy; got != testGroup {
		t.Errorf("the other resource's group holds %s, want %s", got, testGroup)
	}
	fake.dropBucket(testBucketName)
	_, err = setBucketWrites(t.Context(), store, testOwner, testBucketName, writesPaused)
	if !errors.Is(err, errBucketMissing) {
		t.Errorf("error = %v, want errBucketMissing", err)
	}
}

func TestBucketUsageDecidesWrites(t *testing.T) {
	usage := bucketUsage{}
	spec := &locov1alpha1.BucketSpec{BucketName: testBucketName, QuotaBytes: 100}
	now := time.Date(2027, time.January, 4, 10, 0, 0, 0, time.UTC)
	if got := usage.writes(spec, now); got != writesUnknown {
		t.Errorf("before any read: %d, want unknown", got)
	}
	sizes := map[int64]bucketWrites{0: writesAllowed, 99: writesAllowed, 100: writesPaused, 101: writesPaused}
	for size, want := range sizes {
		now = now.Add(time.Minute)
		usage.accept(rustfs.Usage{Sizes: map[string]int64{testBucketName: size}, Updated: now}, 0)
		if got := usage.writes(spec, now); got != want {
			t.Errorf("size %d of 100: %d, want %d", size, got, want)
		}
	}
	now = now.Add(time.Minute)
	usage.accept(rustfs.Usage{Sizes: map[string]int64{testBucketName: 101}, Updated: now}, 0)
	usage.accept(rustfs.Usage{Sizes: map[string]int64{testBucketName: 0}, Updated: now.Add(-time.Second)}, 0)
	if got := usage.writes(spec, now); got != writesPaused {
		t.Errorf("after an older publication: %d, want the newer one's paused", got)
	}
	if got := usage.writes(spec, now.Add(bucketUsageMinAge+time.Second)); got != writesUnknown {
		t.Errorf("sizes past their age: %d, want unknown", got)
	}
	now = now.Add(time.Hour)
	usage.accept(rustfs.Usage{Sizes: map[string]int64{testBucketName: 0}, Updated: now}, 0)
	if got := usage.writes(spec, now.Add(bucketUsageMinAge+time.Second)); got != writesAllowed {
		t.Errorf("an hour-long pass: sizes 31 minutes old are %d, want still counted", got)
	}
	usage.accept(rustfs.Usage{Sizes: map[string]int64{testOtherBucket: 1000}, Updated: now.Add(time.Minute)}, 0)
	if got := usage.writes(spec, now.Add(time.Minute)); got != writesUnknown {
		t.Errorf("a read that did not count the bucket: %d, want unknown", got)
	}
}

func TestSyncBucketRevokesOnlyItsOwnOldKeys(t *testing.T) {
	fake, store := newTestStore(t)
	other := &locov1alpha1.BucketSpec{BucketName: testOtherBucket, QuotaBytes: 1}
	otherKeys := []bucketKeyPair{{testOtherKey, "other-secret"}}
	if _, err := syncBucket(t.Context(), store, testOtherOwner, other, otherKeys, writesUnknown); err != nil {
		t.Fatalf("sync the other bucket: %v", err)
	}
	spec := &locov1alpha1.BucketSpec{BucketName: testBucketName, QuotaBytes: 1}
	rotating := []bucketKeyPair{{testCurrentKey, testCurrentSecret}, {testPreviousKey, testPreviousSecret}}
	if _, err := syncBucket(t.Context(), store, testOwner, spec, rotating, writesUnknown); err != nil {
		t.Fatalf("sync during the rotation: %v", err)
	}
	fake.takeCalls()

	if _, err := syncBucket(t.Context(), store, testOwner, spec, rotating[:1], writesUnknown); err != nil {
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
		owner string
		spec  *locov1alpha1.BucketSpec
		key   string
	}{
		{testOwner, &locov1alpha1.BucketSpec{BucketName: testBucketName, QuotaBytes: 1}, testCurrentKey},
		{testOtherOwner, &locov1alpha1.BucketSpec{BucketName: testOtherBucket, QuotaBytes: 1}, testOtherKey},
	} {
		pairs := []bucketKeyPair{{bucket.key, "secret"}}
		if _, err := syncBucket(t.Context(), store, bucket.owner, bucket.spec, pairs, writesUnknown); err != nil {
			t.Fatalf("sync %s: %v", bucket.spec.BucketName, err)
		}
	}

	for range 2 {
		if err := removeBucket(t.Context(), store, testOwner, testBucketName, nil); err != nil {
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
	if _, ok := state.groups[testGroup]; ok {
		t.Error("its group kept")
	}
	if _, ok := state.policies[testGroup]; ok {
		t.Error("its policy kept")
	}
	if _, ok := state.policies[testGroup+".readonly"]; ok {
		t.Error("its paused policy kept")
	}
	if _, ok := state.buckets[testOtherBucket]; !ok || state.users[testOtherKey] == "" ||
		state.policies["bucket-invoices"] == "" || len(state.groups["bucket-invoices"].members) != 1 {
		t.Errorf("the other bucket changed: %+v", state)
	}
}

func TestSyncBucketReportsOnlyTheStatusAndCode(t *testing.T) {
	fake, store := newTestStore(t)
	fake.setFailing("PUT bucket?lifecycle", true)
	spec := &locov1alpha1.BucketSpec{BucketName: testBucketName, QuotaBytes: 1}
	keys := []bucketKeyPair{{testCurrentKey, testCurrentSecret}}
	_, err := syncBucket(t.Context(), store, testOwner, spec, keys, writesUnknown)
	if err == nil || err.Error() != "set expiry rules: rustfs answered 503 SlowDown" {
		t.Fatalf("error = %v, want the step, status and code", err)
	}
}

func TestSyncBucketRefusesABucketOfAnotherResource(t *testing.T) {
	fake, store := newTestStore(t)
	spec := &locov1alpha1.BucketSpec{BucketName: testBucketName, QuotaBytes: 1}
	keys := []bucketKeyPair{{testCurrentKey, testCurrentSecret}}
	for name, bucket := range map[string]fakeBucket{
		"tagged for another resource": {owner: testOtherOwner},
		"untagged with objects":       {objects: 3},
	} {
		fake.putBucket(testBucketName, bucket.owner, bucket.objects)
		_, err := syncBucket(t.Context(), store, testOwner, spec, keys, writesUnknown)
		if !errors.Is(err, errBucketTaken) {
			t.Errorf("%s: sync error = %v, want errBucketTaken", name, err)
		}
		if state := fake.state(); len(state.users) != 0 || state.buckets[testBucketName].owner != bucket.owner {
			t.Errorf("%s: sync changed the pool: %+v", name, state)
		}
		if err := removeBucket(t.Context(), store, testOwner, testBucketName, nil); !errors.Is(err, errBucketTaken) {
			t.Errorf("%s: remove error = %v, want errBucketTaken", name, err)
		}
		if _, ok := fake.state().buckets[testBucketName]; !ok {
			t.Errorf("%s: remove deleted another resource's bucket", name)
		}
	}
}

func TestSyncBucketClaimsAnEmptyUntaggedBucket(t *testing.T) {
	fake, store := newTestStore(t)
	fake.putBucket(testBucketName, "", 0)
	spec := &locov1alpha1.BucketSpec{BucketName: testBucketName, QuotaBytes: 1}
	if _, err := syncBucket(t.Context(), store, testOwner, spec, nil, writesUnknown); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if owner := fake.state().buckets[testBucketName].owner; owner != testOwner {
		t.Errorf("owner = %q, want %q", owner, testOwner)
	}
}

func TestRemoveBucketRevokesKeysOutsideTheGroup(t *testing.T) {
	fake, store := newTestStore(t)
	spec := &locov1alpha1.BucketSpec{BucketName: testBucketName, QuotaBytes: 1}
	if _, err := syncBucket(t.Context(), store, testOwner, spec, nil, writesUnknown); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if err := store.PutUser(t.Context(), "stranded", "stranded-secret"); err != nil {
		t.Fatal(err)
	}
	if err := removeBucket(t.Context(), store, testOwner, testBucketName, []string{"stranded"}); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, ok := fake.state().users["stranded"]; ok {
		t.Error("a key the group missed outlived its bucket")
	}
}

func TestSyncBucketLosesAConcurrentClaim(t *testing.T) {
	fake, store := newTestStore(t)
	fake.setRival(testOtherOwner)
	spec := &locov1alpha1.BucketSpec{BucketName: testBucketName, QuotaBytes: 1}
	keys := []bucketKeyPair{{testCurrentKey, testCurrentSecret}}
	_, err := syncBucket(t.Context(), store, testOwner, spec, keys, writesUnknown)
	if !errors.Is(err, errBucketTaken) {
		t.Fatalf("sync error = %v, want errBucketTaken", err)
	}
	if users := fake.state().users; len(users) != 0 {
		t.Errorf("the losing claim granted keys: %v", users)
	}
}

func TestRemoveBucketLeavesASameNameGroupAndPolicyWithoutItsBucket(t *testing.T) {
	fake, store := newTestStore(t)
	spec := &locov1alpha1.BucketSpec{BucketName: testBucketName, QuotaBytes: 1}
	otherKeys := []bucketKeyPair{{testOtherKey, "secret"}}
	if _, err := syncBucket(t.Context(), store, testOtherOwner, spec, otherKeys, writesUnknown); err != nil {
		t.Fatalf("sync: %v", err)
	}
	fake.dropBucket(testBucketName)
	if err := removeBucket(t.Context(), store, testOwner, testBucketName, []string{testCurrentKey}); err != nil {
		t.Fatalf("remove: %v", err)
	}
	state := fake.state()
	name := bucketPolicy(testBucketName)
	if state.policies[name] == "" || len(state.groups[name].members) != 1 {
		t.Errorf("removing a missing bucket touched the same-name group or policy: %+v", state)
	}
}

package controller

import (
	"errors"
	"slices"
	"strings"
	"testing"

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
	testExpiryPrefix   = "tmp/"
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
		ExpiryRules: []locov1alpha1.BucketExpiryRule{{Prefix: "", Days: 30}, {Prefix: testExpiryPrefix, Days: 1}},
	}
	pairs := []bucketKeyPair{{testCurrentKey, testCurrentSecret}, {testPreviousKey, testPreviousSecret}}

	if err := syncBucket(t.Context(), store, testOwner, spec, pairs); err != nil {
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

func TestSyncBucketHoldsExactlyItsCORSRules(t *testing.T) {
	fake, store := newTestStore(t)
	rule := locov1alpha1.BucketCORSRule{
		Origins: []string{"https://app.example.com", "http://localhost:*"}, Methods: []string{"GET", "PUT"},
		RequestHeaders: []string{"*"}, ExposedHeaders: []string{"ETag"}, MaxAgeSeconds: 3600,
	}
	const want = "<CORSConfiguration><CORSRule><AllowedOrigin>https://app.example.com</AllowedOrigin>" +
		"<AllowedOrigin>http://localhost:*</AllowedOrigin><AllowedMethod>GET</AllowedMethod>" +
		"<AllowedMethod>PUT</AllowedMethod><AllowedHeader>*</AllowedHeader><ExposeHeader>ETag</ExposeHeader>" +
		"<MaxAgeSeconds>3600</MaxAgeSeconds></CORSRule></CORSConfiguration>"
	for _, step := range []struct {
		rules []locov1alpha1.BucketCORSRule
		want  string
	}{
		{rules: []locov1alpha1.BucketCORSRule{rule}, want: want},
		{rules: nil, want: ""},
	} {
		spec := &locov1alpha1.BucketSpec{BucketName: testBucketName, CORSRules: step.rules}
		if err := syncBucket(t.Context(), store, testOwner, spec, nil); err != nil {
			t.Fatalf("sync: %v", err)
		}
		if got := fake.state().buckets[testBucketName].cors; got != step.want {
			t.Errorf("%d rules: the store holds %q, want %q", len(step.rules), got, step.want)
		}
	}
}

func TestSyncBucketPausesWritesWhileItsOrganizationIsFull(t *testing.T) {
	fake, store := newTestStore(t)
	keys := []bucketKeyPair{{testCurrentKey, testCurrentSecret}}
	for _, step := range []struct {
		full       bool
		keys       []bucketKeyPair
		wantPolicy string
	}{
		{full: true, keys: nil, wantPolicy: ""},
		{full: true, keys: keys, wantPolicy: pausedPolicy(testBucketName)},
		{full: false, keys: keys, wantPolicy: testGroup},
		{full: true, keys: keys, wantPolicy: pausedPolicy(testBucketName)},
	} {
		spec := &locov1alpha1.BucketSpec{BucketName: testBucketName, OrgStorageFull: step.full}
		if err := syncBucket(t.Context(), store, testOwner, spec, step.keys); err != nil {
			t.Fatalf("sync: %v", err)
		}
		if got := fake.state().groups[testGroup].policy; got != step.wantPolicy {
			t.Errorf("organization full %t with %d keys: policy %q, want %q",
				step.full, len(step.keys), got, step.wantPolicy)
		}
	}
}

func TestSyncBucketStopsWritesAndExpiryWhileItsOrganizationIsSuspended(t *testing.T) {
	fake, store := newTestStore(t)
	keys := []bucketKeyPair{{testCurrentKey, testCurrentSecret}}
	spec := &locov1alpha1.BucketSpec{
		BucketName: testBucketName, ExpiryRules: []locov1alpha1.BucketExpiryRule{{Prefix: testExpiryPrefix, Days: 1}},
	}
	for _, suspended := range []bool{false, true, false} {
		spec.OrgSuspended = suspended
		if err := syncBucket(t.Context(), store, testOwner, spec, keys); err != nil {
			t.Fatalf("sync: %v", err)
		}
		state := fake.state()
		wantPolicy := testGroup
		if suspended {
			wantPolicy = pausedPolicy(testBucketName)
		}
		if got := state.groups[testGroup].policy; got != wantPolicy {
			t.Errorf("suspended %t: policy %q, want %q", suspended, got, wantPolicy)
		}
		lifecycle := state.buckets[testBucketName].lifecycle
		if expires := strings.Contains(lifecycle, "<Expiration>"); expires == suspended {
			t.Errorf("suspended %t: lifecycle %s", suspended, lifecycle)
		}
	}
}

func TestSyncBucketRevokesOnlyItsOwnOldKeys(t *testing.T) {
	fake, store := newTestStore(t)
	other := &locov1alpha1.BucketSpec{BucketName: testOtherBucket}
	otherKeys := []bucketKeyPair{{testOtherKey, "other-secret"}}
	if err := syncBucket(t.Context(), store, testOtherOwner, other, otherKeys); err != nil {
		t.Fatalf("sync the other bucket: %v", err)
	}
	spec := &locov1alpha1.BucketSpec{BucketName: testBucketName}
	rotating := []bucketKeyPair{{testCurrentKey, testCurrentSecret}, {testPreviousKey, testPreviousSecret}}
	if err := syncBucket(t.Context(), store, testOwner, spec, rotating); err != nil {
		t.Fatalf("sync during the rotation: %v", err)
	}
	fake.takeCalls()

	if err := syncBucket(t.Context(), store, testOwner, spec, rotating[:1]); err != nil {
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
		{testOwner, &locov1alpha1.BucketSpec{BucketName: testBucketName}, testCurrentKey},
		{testOtherOwner, &locov1alpha1.BucketSpec{BucketName: testOtherBucket}, testOtherKey},
	} {
		pairs := []bucketKeyPair{{bucket.key, "secret"}}
		if err := syncBucket(t.Context(), store, bucket.owner, bucket.spec, pairs); err != nil {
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
	spec := &locov1alpha1.BucketSpec{BucketName: testBucketName}
	keys := []bucketKeyPair{{testCurrentKey, testCurrentSecret}}
	err := syncBucket(t.Context(), store, testOwner, spec, keys)
	if err == nil || err.Error() != "set expiry rules: rustfs answered 503 SlowDown" {
		t.Fatalf("error = %v, want the step, status and code", err)
	}
}

func TestSyncBucketRefusesABucketOfAnotherResource(t *testing.T) {
	fake, store := newTestStore(t)
	spec := &locov1alpha1.BucketSpec{BucketName: testBucketName}
	keys := []bucketKeyPair{{testCurrentKey, testCurrentSecret}}
	for name, bucket := range map[string]fakeBucket{
		"tagged for another resource": {owner: testOtherOwner},
		"untagged with objects":       {objects: 3},
	} {
		fake.putBucket(testBucketName, bucket.owner, bucket.objects)
		err := syncBucket(t.Context(), store, testOwner, spec, keys)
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
	spec := &locov1alpha1.BucketSpec{BucketName: testBucketName}
	if err := syncBucket(t.Context(), store, testOwner, spec, nil); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if owner := fake.state().buckets[testBucketName].owner; owner != testOwner {
		t.Errorf("owner = %q, want %q", owner, testOwner)
	}
}

func TestRemoveBucketRevokesKeysOutsideTheGroup(t *testing.T) {
	fake, store := newTestStore(t)
	spec := &locov1alpha1.BucketSpec{BucketName: testBucketName}
	if err := syncBucket(t.Context(), store, testOwner, spec, nil); err != nil {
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
	spec := &locov1alpha1.BucketSpec{BucketName: testBucketName}
	keys := []bucketKeyPair{{testCurrentKey, testCurrentSecret}}
	err := syncBucket(t.Context(), store, testOwner, spec, keys)
	if !errors.Is(err, errBucketTaken) {
		t.Fatalf("sync error = %v, want errBucketTaken", err)
	}
	if users := fake.state().users; len(users) != 0 {
		t.Errorf("the losing claim granted keys: %v", users)
	}
}

func TestRemoveBucketLeavesASameNameGroupAndPolicyWithoutItsBucket(t *testing.T) {
	fake, store := newTestStore(t)
	spec := &locov1alpha1.BucketSpec{BucketName: testBucketName}
	otherKeys := []bucketKeyPair{{testOtherKey, "secret"}}
	if err := syncBucket(t.Context(), store, testOtherOwner, spec, otherKeys); err != nil {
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

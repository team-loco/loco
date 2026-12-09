package controller

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/team-loco/loco/controller/internal/rustfs"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const fakeRootSecretKey = "fake-root-secret"

func TestBootstrapBucketMatchesTheLiveKeysAndExpiryRules(t *testing.T) {
	background := context.Background()
	fake, endpoint := newFakeRustFS(t)
	fake.users["revoked"] = fakeUser{secret: "revoked-secret", policy: bucketPolicy}
	server := rustfs.New(endpoint, testRegion, fakeRootAccessKey, fakeRootSecretKey, bucketHTTP)
	spec := &locov1alpha1.BucketSpec{
		BucketName:  testBucketName,
		ExpiryRules: []locov1alpha1.BucketExpiryRule{{Prefix: "", Days: 30}, {Prefix: "tmp/", Days: 1}},
	}
	graceEnds := time.Date(2026, time.December, 10, 9, 0, 0, 0, time.UTC)
	current := locov1alpha1.BucketKeyPair{AccessKeyID: testCurrentKey, SecretAccessKey: "current-secret"}
	previous := locov1alpha1.BucketKeyPair{
		AccessKeyID: "previous", SecretAccessKey: "previous-secret", ExpiresAt: graceEnds,
	}

	expiry, err := bootstrapBucket(background, server, spec, []locov1alpha1.BucketKeyPair{current, previous})
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if !expiry.Equal(graceEnds) {
		t.Errorf("next expiry = %v, want the previous pair's %v", expiry, graceEnds)
	}
	users, lifecycle := fake.state(spec.BucketName)
	want := map[string]fakeUser{
		testCurrentKey: {secret: "current-secret", policy: bucketPolicy},
		"previous":     {secret: "previous-secret", policy: bucketPolicy},
	}
	if len(users) != len(want) || users[testCurrentKey] != want[testCurrentKey] ||
		users["previous"] != want["previous"] {
		t.Errorf("users = %+v, want %+v", users, want)
	}
	policy := fake.policies[bucketPolicy]
	for _, grant := range []string{`"arn:aws:s3:::uploads"`, `"arn:aws:s3:::uploads/*"`, `"s3:PutObject"`} {
		if !strings.Contains(policy, grant) {
			t.Errorf("application policy %s lacks %s", policy, grant)
		}
	}
	if strings.Contains(policy, "s3:*") || strings.Contains(policy, "PutBucket") {
		t.Errorf("application policy %s grants more than object access", policy)
	}
	for _, rule := range []string{
		"<Filter><Prefix></Prefix></Filter><Status>Enabled</Status><Expiration><Days>30</Days>",
		"<Filter><Prefix>tmp/</Prefix></Filter><Status>Enabled</Status><Expiration><Days>1</Days>",
	} {
		if !strings.Contains(lifecycle, rule) {
			t.Errorf("lifecycle %s lacks %s", lifecycle, rule)
		}
	}

	rotated := locov1alpha1.BucketKeyPair{AccessKeyID: testCurrentKey, SecretAccessKey: "rotated-secret"}
	spec.ExpiryRules = nil
	expiry, err = bootstrapBucket(background, server, spec, []locov1alpha1.BucketKeyPair{rotated})
	if err != nil {
		t.Fatalf("bootstrap after the grace period: %v", err)
	}
	if !expiry.IsZero() {
		t.Errorf("next expiry = %v with no previous pair", expiry)
	}
	users, lifecycle = fake.state(spec.BucketName)
	if len(users) != 1 || users[testCurrentKey] != (fakeUser{secret: "rotated-secret", policy: bucketPolicy}) {
		t.Errorf("users = %+v, want only current with its rotated secret", users)
	}
	if lifecycle != "" {
		t.Errorf("lifecycle = %s, want none without expiry rules", lifecycle)
	}
}

func TestBootstrapBucketReportsWhatTheServerRefused(t *testing.T) {
	fake, endpoint := newFakeRustFS(t)
	fake.setFailing(true)
	server := rustfs.New(endpoint, testRegion, fakeRootAccessKey, fakeRootSecretKey, bucketHTTP)
	_, err := bootstrapBucket(context.Background(), server, &locov1alpha1.BucketSpec{BucketName: testBucketName}, nil)
	if err == nil || !strings.Contains(err.Error(), "create bucket") ||
		!strings.Contains(err.Error(), "InternalError") {
		t.Fatalf("error = %v, want the refused step and the server's code", err)
	}
}

func TestRefusedRequestsReportOnlyAShortErrorCode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, "<Error><Code>Access denied for uploads/secret.txt?X-Amz-Signature=abc</Code></Error>")
	}))
	t.Cleanup(server.Close)
	client := rustfs.New(server.URL, testRegion, fakeRootAccessKey, fakeRootSecretKey, bucketHTTP)
	err := client.CreateBucket(context.Background(), testBucketName)
	if err == nil || err.Error() != "rustfs answered 403 unknown" {
		t.Fatalf("error = %v, want only the status and an unknown code", err)
	}
}

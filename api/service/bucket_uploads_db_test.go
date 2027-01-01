package service

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect/v2"

	"github.com/team-loco/loco/api/audit"
	genDb "github.com/team-loco/loco/api/gen/db"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const (
	stubUploadID   = "upload-1"
	stubPartsPage  = 2
	testUploadKey  = "photos/a+b é.png"
	testUploadType = "image/png"
)

// stubUploads answers the multipart requests of one upload as an S3 store does.
type stubUploads struct {
	mu          sync.Mutex
	key         string
	contentType string
	parts       []string
	object      string
	completed   bool
	aborted     bool
	// completing runs before the object is made.
	completing func()
}

func (s *stubUploads) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key, query := strings.TrimPrefix(r.URL.Path, "/"), r.URL.Query()
	if r.Method == http.MethodPost && query.Has("uploads") {
		s.key, s.contentType = key, r.Header.Get("Content-Type")
		writeStub(
			w,
			`<InitiateMultipartUploadResult><UploadId>`+stubUploadID+`</UploadId></InitiateMultipartUploadResult>`,
		)
		return
	}
	if key != s.key || query.Get("uploadId") != stubUploadID || s.completed || s.aborted {
		w.WriteHeader(http.StatusNotFound)
		writeStub(w, `<Error><Code>NoSuchUpload</Code><Message>no upload</Message></Error>`)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	switch r.Method {
	case http.MethodPut:
		s.parts = append(s.parts, string(body))
	case http.MethodGet:
		s.listParts(w, query.Get("part-number-marker"))
	case http.MethodPost:
		s.complete(w, body)
	case http.MethodDelete:
		s.aborted = true
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *stubUploads) listParts(w http.ResponseWriter, marker string) {
	first := 0
	if marker != "" {
		var err error
		if first, err = strconv.Atoi(marker); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	last := min(first+stubPartsPage, len(s.parts))
	var listed strings.Builder
	for i := first; i < last; i++ {
		fmt.Fprintf(&listed, `<Part><PartNumber>%d</PartNumber><ETag>etag-%d</ETag><Size>%d</Size></Part>`,
			i+1, i+1, len(s.parts[i]))
	}
	writeStub(w, fmt.Sprintf(`<ListPartsResult><IsTruncated>%t</IsTruncated>`+
		`<NextPartNumberMarker>%d</NextPartNumberMarker>%s</ListPartsResult>`, last < len(s.parts), last, listed.String()))
}

func (s *stubUploads) complete(w http.ResponseWriter, body []byte) {
	var request struct {
		Parts []struct {
			PartNumber int    `xml:"PartNumber"`
			ETag       string `xml:"ETag"`
		} `xml:"Part"`
	}
	if err := xml.Unmarshal(body, &request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	for _, part := range request.Parts {
		if part.ETag != fmt.Sprintf("etag-%d", part.PartNumber) {
			http.Error(w, "wrong etag", http.StatusBadRequest)
			return
		}
		s.object += s.parts[part.PartNumber-1]
	}
	if s.completing != nil {
		s.completing()
	}
	s.completed = true
	writeStub(w, `<CompleteMultipartUploadResult><ETag>etag</ETag></CompleteMultipartUploadResult>`)
}

func (b *bucketFixture) createUpload() *resourcev1.CreateBucketUploadRequest {
	return &resourcev1.CreateBucketUploadRequest{
		ResourceId: b.bucketID.String(), EnvironmentId: b.envID.String(),
		Key: testUploadKey, SizeBytes: 7, ContentType: testUploadType,
	}
}

func (b *bucketFixture) signParts(first, count int32) *resourcev1.SignBucketUploadPartsRequest {
	return &resourcev1.SignBucketUploadPartsRequest{
		ResourceId: b.bucketID.String(), EnvironmentId: b.envID.String(),
		Key: testUploadKey, UploadId: stubUploadID, FirstPartNumber: first, PartCount: count,
	}
}

func (b *bucketFixture) completeUpload(key string, size int64) *resourcev1.CompleteBucketUploadRequest {
	return &resourcev1.CompleteBucketUploadRequest{
		ResourceId: b.bucketID.String(), EnvironmentId: b.envID.String(),
		Key: key, UploadId: stubUploadID, SizeBytes: size,
	}
}

func (b *bucketFixture) abortUpload() *resourcev1.AbortBucketUploadRequest {
	return &resourcev1.AbortBucketUploadRequest{
		ResourceId: b.bucketID.String(), EnvironmentId: b.envID.String(), Key: testUploadKey, UploadId: stubUploadID,
	}
}

func TestBucketUploadStoresThePartsSentToItsSignedURLs(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	store := &stubUploads{}
	b.serveObjects(t, store)
	ctx := b.as(t, genDb.ScopeWrite)

	created, err := b.resources.CreateBucketUpload(ctx, b.createUpload())
	if err != nil || created.GetUploadId() != stubUploadID || created.GetPartSizeBytes() != 64<<20 {
		t.Fatalf("create = %v, %v", created, err)
	}
	if store.key != testUploadKey || store.contentType != testUploadType {
		t.Fatalf("store got key %q of type %q", store.key, store.contentType)
	}
	signed, err := b.resources.SignBucketUploadParts(ctx, b.signParts(1, 3))
	if err != nil || len(signed.GetUrls()) != 3 {
		t.Fatalf("sign = %v, %v, want three URLs", signed, err)
	}
	for i, part := range []string{"abc", "def", "g"} {
		if want := fmt.Sprintf("partNumber=%d&", i+1); !strings.Contains(signed.GetUrls()[i], want) {
			t.Fatalf("URL %d does not hold %s", i, want)
		}
		sendPart(t, b.resources.placer.config.HTTPClient, signed.GetUrls()[i], part)
	}

	if _, err = b.resources.CompleteBucketUpload(ctx, b.completeUpload("other.png", 7)); connect.CodeOf(err) !=
		connect.CodeNotFound {
		t.Fatalf("complete under another key: %v, want NotFound", err)
	}
	if _, err = b.resources.CompleteBucketUpload(ctx, b.completeUpload(testUploadKey, 8)); connect.CodeOf(err) !=
		connect.CodeFailedPrecondition || store.completed {
		t.Fatalf("complete with a wrong size: %v, completed %v, want FailedPrecondition", err, store.completed)
	}
	caller, disconnect := context.WithCancel(ctx)
	defer disconnect()
	store.completing = disconnect
	if _, err = b.resources.CompleteBucketUpload(caller, b.completeUpload(testUploadKey, 7)); err != nil {
		t.Fatalf("complete for a caller that disconnects meanwhile: %v", err)
	}
	if store.object != "abcdefg" {
		t.Fatalf("object = %q, want the parts in order", store.object)
	}
	var key string
	var size int64
	if err = b.pool.QueryRow(t.Context(),
		`SELECT data->>'key', (data->>'size_bytes')::bigint FROM audit_log WHERE action = $1 AND target_id = $2`,
		audit.BucketObjectUploaded, b.bucketID,
	).Scan(&key, &size); err != nil || key != testUploadKey || size != 7 {
		t.Fatalf("audited %q of %d bytes, %v", key, size, err)
	}
	if _, err = b.resources.AbortBucketUpload(ctx, b.abortUpload()); err != nil {
		t.Fatalf("abort an upload that is gone: %v", err)
	}
}

func sendPart(t *testing.T, client *http.Client, url, content string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, url, strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT a part: %s", resp.Status)
	}
}

func TestBucketUploadsArePausedWithTheOrganizationsStorage(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	store := &stubUploads{}
	b.serveObjects(t, store)
	ctx := b.as(t, genDb.ScopeWrite)
	if _, err := b.resources.CreateBucketUpload(ctx, b.createUpload()); err != nil {
		t.Fatal(err)
	}
	if _, err := b.pool.Exec(t.Context(), `
INSERT INTO org_bucket_storage (org_id, used_bytes, uncounted_buckets, writes_paused)
SELECT w.org_id, 1, 0, true FROM workspaces w WHERE w.id = $1`, b.workspaceID(t)); err != nil {
		t.Fatal(err)
	}
	_, createErr := b.resources.CreateBucketUpload(ctx, b.createUpload())
	_, signErr := b.resources.SignBucketUploadParts(ctx, b.signParts(1, 1))
	_, completeErr := b.resources.CompleteBucketUpload(ctx, b.completeUpload(testUploadKey, 0))
	for call, err := range map[string]error{
		"create upload": createErr, "sign upload": signErr, "complete upload": completeErr,
	} {
		if connect.CodeOf(err) != connect.CodeFailedPrecondition ||
			!strings.Contains(err.Error(), "uploads are paused") {
			t.Errorf("%s while paused: %v, want FailedPrecondition that says uploads are paused", call, err)
		}
	}
	if _, err := b.resources.AbortBucketUpload(ctx, b.abortUpload()); err != nil || !store.aborted {
		t.Fatalf("abort while paused: %v, aborted %v", err, store.aborted)
	}
}

func TestBucketUploadsAreRefusedWhileTheOrganizationIsSuspended(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	b.serveObjects(t, &stubUploads{})
	b.mustSuspend(t)
	_, err := b.resources.CreateBucketUpload(b.as(t, genDb.ScopeWrite), b.createUpload())
	wantSuspendedError(t, err)
}

func TestBucketUploadsNeedWrite(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	ctx := b.as(t, genDb.ScopeRead)
	_, createErr := b.resources.CreateBucketUpload(ctx, b.createUpload())
	_, signErr := b.resources.SignBucketUploadParts(ctx, b.signParts(1, 1))
	_, completeErr := b.resources.CompleteBucketUpload(ctx, b.completeUpload(testUploadKey, 7))
	_, abortErr := b.resources.AbortBucketUpload(ctx, b.abortUpload())
	for call, err := range map[string]error{
		"create upload": createErr, "sign upload": signErr, "complete upload": completeErr, "abort upload": abortErr,
	} {
		if connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Errorf("%s as a reader: %v, want PermissionDenied", call, err)
		}
	}
}

func TestUploadPartsFitAnyObjectInTheirLimit(t *testing.T) {
	t.Parallel()
	for size, want := range map[int64]int64{
		0:                      minUploadPartBytes,
		maxUploadParts << 26:   minUploadPartBytes,
		maxUploadParts<<26 + 1: minUploadPartBytes + 1,
		5 << 40:                549755814,
	} {
		if got := uploadPartBytes(size); got != want || got*maxUploadParts < size {
			t.Errorf("part size of %d bytes = %d, want %d", size, got, want)
		}
	}
}

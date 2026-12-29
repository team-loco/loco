package bucketobjects

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testEndpoint = "https://s3.apps.example.test"
	testName     = "photos-0a1b2c3d"
	bucketHost   = testName + ".s3.apps.example.test"
)

// pool answers S3 requests as the shared store does and records each request's host and path.
type pool struct {
	mu       sync.Mutex
	requests []*http.Request
	// noBucket answers as a store that does not hold the bucket yet.
	noBucket bool
}

func (p *pool) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.requests = append(p.requests, r.Clone(context.Background()))
	p.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2":
		w.Header().Set("Content-Type", "application/xml")
		if _, err := w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult><Name>` + testName + `</Name><Prefix>docs/</Prefix><KeyCount>2</KeyCount>
<CommonPrefixes><Prefix>docs/old/</Prefix></CommonPrefixes>
<Contents><Key>docs/a.txt</Key><Size>5</Size><LastModified>2026-12-01T00:00:00.000Z</LastModified></Contents>
</ListBucketResult>`)); err != nil {
			panic(err)
		}
	case r.Method == http.MethodHead && (strings.HasSuffix(r.URL.Path, "/missing") || p.noBucket):
		w.WriteHeader(http.StatusNotFound)
	default:
		w.WriteHeader(http.StatusOK)
	}
}

// newTestClient returns a client whose every connection reaches the pool, whatever host it dials.
func newTestClient(t *testing.T) (*Client, *pool) {
	t.Helper()
	return newTestClientAt(t, testEndpoint, false)
}

func newTestClientAt(t *testing.T, endpoint string, pathStyle bool) (*Client, *pool) {
	t.Helper()
	store := &pool{}
	server := httptest.NewTLSServer(store)
	t.Cleanup(server.Close)
	httpClient := server.Client()
	base, ok := httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("httptest transport is %T", httpClient.Transport)
	}
	transport := base.Clone()
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	// httptest's certificate names example.com.
	transport.TLSClientConfig.ServerName = "example.com"
	httpClient.Transport = transport
	return New(httpClient, Bucket{
		Endpoint: endpoint, PathStyle: pathStyle, Region: "us-test-1", Name: testName,
		AccessKeyID: "AKIDEXAMPLE", SecretAccessKey: "secret",
	}), store
}

func TestRequestsAddressTheBucketByItsHost(t *testing.T) {
	client, store := newTestClient(t)
	page, err := client.List(t.Context(), "docs/", "", 10)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(page.Folders) != 1 || len(page.Objects) != 1 || page.Objects[0].Key != "docs/a.txt" {
		t.Fatalf("page = %+v, want one folder and docs/a.txt", page)
	}
	if err = client.Delete(t.Context(), "docs/a.txt"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if len(store.requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(store.requests))
	}
	for _, request := range store.requests {
		if request.Host != bucketHost {
			t.Errorf("%s %s host = %q, want %q", request.Method, request.URL.Path, request.Host, bucketHost)
		}
		if strings.HasPrefix(request.URL.Path, "/"+testName) {
			t.Errorf("%s path %q names the bucket, want it only in the host", request.Method, request.URL.Path)
		}
		if !strings.Contains(request.Header.Get("Authorization"), "Credential=AKIDEXAMPLE/") {
			t.Errorf(
				"%s authorization = %q, want the bucket's key",
				request.Method,
				request.Header.Get("Authorization"),
			)
		}
	}
}

func TestPathStyleRequestsAndLinksKeepTheEndpointsHost(t *testing.T) {
	const host = "s3-us-test-1.example.test"
	client, store := newTestClientAt(t, "https://"+host, true)
	if _, err := client.List(t.Context(), "docs/", "", 10); err != nil {
		t.Fatalf("list: %v", err)
	}
	link, err := client.Link(t.Context(), "docs/a.txt", time.Hour)
	if err != nil {
		t.Fatalf("link: %v", err)
	}
	if want := "https://" + host + "/" + testName + "/docs/a.txt?"; !strings.HasPrefix(link, want) {
		t.Errorf("link = %s, want it to start with %s", link, want)
	}
	for _, request := range store.requests {
		if request.Host != host || !strings.HasPrefix(request.URL.Path, "/"+testName) {
			t.Errorf("%s %s%s, want the bucket in the path", request.Method, request.Host, request.URL.Path)
		}
	}
}

func TestLinkIsSignedForTheBucketHost(t *testing.T) {
	client, _ := newTestClient(t)
	link, err := client.Link(t.Context(), "docs/a.txt", time.Hour)
	if err != nil {
		t.Fatalf("link: %v", err)
	}
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatalf("parse link %q: %v", link, err)
	}
	if parsed.Scheme != "https" || parsed.Host != bucketHost || parsed.Path != "/docs/a.txt" {
		t.Fatalf("link = %s, want https://%s/docs/a.txt", link, bucketHost)
	}
	if parsed.Query().Get("X-Amz-Expires") != "3600" {
		t.Fatalf("link expires = %q, want 3600", parsed.Query().Get("X-Amz-Expires"))
	}
}

func TestLinkOfAMissingObjectIsNotFound(t *testing.T) {
	client, _ := newTestClient(t)
	if _, err := client.Link(t.Context(), "missing", time.Hour); !errors.Is(err, ErrNotFound) {
		t.Fatalf("link err = %v, want ErrNotFound", err)
	}
}

func TestLinkInABucketTheStoreLacksIsNotReady(t *testing.T) {
	client, store := newTestClient(t)
	store.noBucket = true
	_, err := client.Link(t.Context(), "docs/a.txt", time.Hour)
	if !errors.Is(err, ErrNotReady) || errors.Is(err, ErrNotFound) {
		t.Fatalf("link err = %v, want ErrNotReady and not ErrNotFound", err)
	}
}

// partStore holds one part and records the time each request may take.
type partStore struct {
	limits map[string]time.Duration
}

func (s *partStore) RoundTrip(req *http.Request) (*http.Response, error) {
	deadline, _ := req.Context().Deadline()
	s.limits[req.Method] = time.Until(deadline)
	body := `<ListPartsResult><Part><PartNumber>1</PartNumber><ETag>e</ETag><Size>5</Size></Part></ListPartsResult>`
	if req.Method == http.MethodPost {
		body = `<CompleteMultipartUploadResult><ETag>e</ETag></CompleteMultipartUploadResult>`
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func TestJoiningThePartsOfAnUploadHasLongerThanOtherRequests(t *testing.T) {
	store := &partStore{limits: map[string]time.Duration{}}
	client := New(&http.Client{Transport: store, Timeout: 15 * time.Second}, Bucket{
		Endpoint:        testEndpoint,
		Region:          "us-test-1",
		Name:            testName,
		AccessKeyID:     "AKIDEXAMPLE",
		SecretAccessKey: "secret",
	})
	if err := client.CompleteUpload(t.Context(), "docs/a.txt", "upload-1", 5); err != nil {
		t.Fatal(err)
	}
	if store.limits[http.MethodGet] > 15*time.Second || store.limits[http.MethodPost] < time.Minute {
		t.Errorf("time limits = %v, want at most 15s to list and over a minute to complete", store.limits)
	}
}

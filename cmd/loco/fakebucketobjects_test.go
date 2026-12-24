package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/rogpeppe/go-internal/testscript"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	fakeStorePath      = "/bucket-store"
	fakeStoreDownload  = "StoreDownload"
	fakeObjectPageSize = 50
	fakeSignature      = "5ec2e75ec2e7"

	// The ways the fake store answers a download.
	storeModeOK    = "ok"
	storeModeShort = "short"
	storeModeHang  = "hang"
)

var fakeObjectTime = time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)

// cmdFakeObjects runs a fakeapi subcommand about a bucket's objects and reports whether args named one.
func cmdFakeObjects(ts *testscript.TestScript, api *fakeAPI, neg bool, args []string) bool {
	api.mu.Lock()
	defer api.mu.Unlock()
	bucket := &api.platform.bucket
	switch args[0] {
	case "object":
		if len(args) != 2 && len(args) != 3 {
			ts.Fatalf("usage: fakeapi [!] object <key> [content]; quote escapes as in Go")
		}
		key, err := strconv.Unquote(`"` + args[1] + `"`)
		ts.Check(err)
		checkOrAddObject(ts, bucket, neg, key, args[2:])
	case "objects":
		requireArgs(ts, neg, args, 3, "fakeapi objects <folder> <count>")
		count, err := strconv.Atoi(args[2])
		ts.Check(err)
		for i := range count {
			bucket.put(fmt.Sprintf("%s%04d.txt", args[1], i), []byte("x"))
		}
	case "store-mode":
		requireArgs(ts, neg, args, 2, "fakeapi store-mode ok|short|hang")
		bucket.storeMode = args[1]
	default:
		return false
	}
	return true
}

// checkOrAddObject stores key with the content, or checks whether the bucket holds it without one.
func checkOrAddObject(ts *testscript.TestScript, bucket *fakeBucket, neg bool, key string, content []string) {
	if len(content) == 1 {
		bucket.put(key, []byte(content[0]))
		return
	}
	if _, held := bucket.objects[key]; held == neg {
		ts.Fatalf("fakeapi: bucket holds %q: %v", key, held)
	}
}

func (b *fakeBucket) put(key string, content []byte) {
	if b.objects == nil {
		b.objects = map[string][]byte{}
	}
	b.objects[key] = content
}

func (s *fakeResourceService) CreateResource(
	ctx context.Context,
	req *resourcev1.CreateResourceRequest,
) (*resourcev1.CreateResourceResponse, error) {
	if err := s.recordObjectCall(ctx, "CreateResource"); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	addFakeBucket(s.api.platform, req.GetSlug(), req.GetSpec().GetBucket().GetRegion())
	return &resourcev1.CreateResourceResponse{ResourceId: s.api.platform.resourceBySlug(req.GetSlug()).GetId()}, nil
}

func (s *fakeResourceService) ListBucketObjects(
	ctx context.Context,
	req *resourcev1.ListBucketObjectsRequest,
) (*resourcev1.ListBucketObjectsResponse, error) {
	if err := s.recordObjectCall(ctx, "ListBucketObjects"); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	objects := s.api.platform.bucket.objects
	// A folder's objects by key, and each subfolder once by its prefix.
	names := map[string]bool{}
	for key := range objects {
		if rest, inFolder := strings.CutPrefix(key, req.GetPrefix()); inFolder {
			subfolder, _, nested := strings.Cut(rest, "/")
			if nested {
				names[req.GetPrefix()+subfolder+"/"] = true
			} else {
				names[key] = true
			}
		}
	}
	listed := slices.Sorted(maps.Keys(names))
	start := fakePageStart(req.GetPageToken())
	end := min(start+fakeObjectPageSize, len(listed))
	resp := &resourcev1.ListBucketObjectsResponse{}
	for _, name := range listed[start:end] {
		if strings.HasSuffix(name, "/") {
			resp.Folders = append(resp.Folders, name)
			continue
		}
		resp.Objects = append(resp.Objects, &resourcev1.BucketObject{
			Key: name, SizeBytes: int64(len(objects[name])), LastModified: timestamppb.New(fakeObjectTime),
		})
	}
	if end < len(listed) {
		resp.NextPageToken = strconv.Itoa(end)
	}
	return resp, nil
}

func (s *fakeResourceService) GetBucketObjectURL(
	ctx context.Context,
	req *resourcev1.GetBucketObjectURLRequest,
) (*resourcev1.GetBucketObjectURLResponse, error) {
	if err := s.recordObjectCall(ctx, "GetBucketObjectURL"); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	if _, held := s.api.platform.bucket.objects[req.GetKey()]; !held {
		return nil, connect.NewError(connect.CodeNotFound, "object not found")
	}
	query := url.Values{"key": {req.GetKey()}, "X-Amz-Signature": {fakeSignature}}
	return &resourcev1.GetBucketObjectURLResponse{
		Url: s.api.platform.baseURL + fakeStorePath + "?" + query.Encode(), ExpiresAt: timestamppb.New(fakeObjectTime),
	}, nil
}

func (s *fakeResourceService) DeleteBucketObject(
	ctx context.Context,
	req *resourcev1.DeleteBucketObjectRequest,
) (*resourcev1.DeleteBucketObjectResponse, error) {
	if err := s.recordObjectCall(ctx, "DeleteBucketObject"); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	delete(s.api.platform.bucket.objects, req.GetKey())
	return &resourcev1.DeleteBucketObjectResponse{}, nil
}

// recordObjectCall authenticates and records a call of method.
func (s *fakeResourceService) recordObjectCall(ctx context.Context, method string) error {
	info, _ := connect.CallInfoForServerContext(ctx)
	_, _, err := s.api.authenticate(connect.Spec{Procedure: "/" + method}, info.RequestHeader())
	return err
}

// handleStore answers the signed URLs GetBucketObjectURL returns.
func (f *fakeAPI) handleStore(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	mode := f.platform.bucket.storeMode
	content := f.platform.bucket.objects[r.URL.Query().Get("key")]
	f.mu.Unlock()

	w.Header().Set("Content-Length", strconv.Itoa(len(content)))
	if r.URL.Query().Get("X-Amz-Signature") != fakeSignature {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if mode == storeModeShort || mode == storeModeHang {
		content = content[:len(content)/2]
	}
	if _, err := w.Write(content); err != nil {
		return
	}
	if err := http.NewResponseController(w).Flush(); err != nil {
		return
	}
	f.mu.Lock()
	err := f.record(connect.Spec{Procedure: "/" + fakeStoreDownload}, "")
	f.mu.Unlock()
	if err == nil && mode == storeModeHang {
		<-r.Context().Done()
	}
}

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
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
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/rpcerr"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	storeQueryBucket   = "bucketID"
	storeQueryEnv      = "env"
	fakeStorePath      = "/bucket-store"
	fakeStoreDownload  = "StoreDownload"
	fakeObjectPageSize = 50
	fakeSignature      = "5ec2e75ec2e7"

	// The ways the fake store answers a transfer; it refuses only uploads, and shortens only downloads.
	storeModeOK    = "ok"
	storeModeShort = "short"
	storeModeHang  = "hang"

	storeModeRefuse     = "refuse"
	storeModeRefuseOnce = "refuse-once"
	// storeModeHold answers a part once the script sets another mode.
	storeModeHold = "hold"
	// storeModeLoseCompletion makes the object of a completed upload and answers with an error.
	storeModeLoseCompletion = "lose-completion"
)

var (
	fakeObjectTime = time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
	gzipMagic      = []byte{0x1f, 0x8b}
)

// cmdFakeObjects runs a fakeapi subcommand about buckets' objects and reports whether args named one.
func cmdFakeObjects(ts *testscript.TestScript, api *fakeAPI, neg bool, args []string) bool {
	api.mu.Lock()
	defer api.mu.Unlock()
	switch args[0] {
	case "object":
		if len(args) != 4 && len(args) != 5 {
			ts.Fatalf("usage: fakeapi [!] object <bucket> <environment> <key> [content]; quote escapes as in Go")
		}
		key, err := strconv.Unquote(`"` + args[3] + `"`)
		ts.Check(err)
		objects := scriptObjects(ts, api.platform, args)
		if len(args) == 5 {
			objects[key] = []byte(args[4])
		} else if _, held := objects[key]; held == neg {
			ts.Fatalf("fakeapi: bucket holds %q: %v", key, held)
		}
	case "gzip-object":
		requireArgs(ts, neg, args, 5, "fakeapi gzip-object <bucket> <environment> <key> <content>")
		var stored bytes.Buffer
		w := gzip.NewWriter(&stored)
		_, err := w.Write([]byte(args[4]))
		ts.Check(errors.Join(err, w.Close()))
		scriptObjects(ts, api.platform, args)[args[3]] = stored.Bytes()
	case "objects":
		requireArgs(ts, neg, args, 5, "fakeapi objects <bucket> <environment> <folder> <count>")
		count, err := strconv.Atoi(args[4])
		ts.Check(err)
		objects := scriptObjects(ts, api.platform, args)
		for i := range count {
			objects[fmt.Sprintf("%s%04d.txt", args[3], i)] = []byte("x")
		}
	case "store-mode":
		requireArgs(ts, neg, args, 2, "fakeapi store-mode ok|short|hang|refuse|refuse-once|hold|lose-completion")
		if api.platform.bucket.release != nil {
			close(api.platform.bucket.release)
		}
		api.platform.bucket.release = make(chan struct{})
		api.platform.bucket.storeMode = args[1]
	case "calls":
		requireArgs(ts, neg, args, 3, "fakeapi calls <method> <count>")
		count, err := strconv.Atoi(args[2])
		ts.Check(err)
		calls := 0
		for _, call := range api.calls {
			if call.method == args[1] {
				calls++
			}
		}
		if calls != count {
			ts.Fatalf("fakeapi: %s was called %d times, want %d", args[1], calls, count)
		}
	case "unfinished-upload":
		requireArgs(ts, false, args, 1, "fakeapi [!] unfinished-upload")
		if neg == (len(api.platform.bucket.uploads) > 0) {
			ts.Fatalf("fakeapi: unfinished uploads = %v", api.platform.bucket.uploads)
		}
	default:
		return false
	}
	return true
}

// scriptObjects returns the objects of the bucket args[1] in the environment args[2].
func scriptObjects(ts *testscript.TestScript, platform *fakePlatform, args []string) map[string][]byte {
	place := bucketPlace(ts, platform, args[1], args[2])
	objects, err := platform.bucketObjects(place.bucketID, place.environmentID)
	ts.Check(err)
	return objects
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
	platform := s.api.platform
	place := slices.IndexFunc(platform.environments, func(env *environmentv1.Environment) bool {
		return env.GetId() == req.GetEnvironmentId()
	})
	if req.GetWorkspaceId() != fakeWorkspaceID || place < 0 {
		return nil, rpcerr.New(connect.CodeNotFound, errFakeEnvironmentNotFound)
	}
	if platform.resourceBySlug(req.GetSlug()) != nil {
		return nil, connect.NewError(connect.CodeAlreadyExists, "resource slug already exists in this workspace")
	}
	if volume := req.GetSpec().GetVolume(); volume != nil {
		id := addFakeVolume(platform, req.GetSlug(), volume, platform.environments[place])
		return &resourcev1.CreateResourceResponse{ResourceId: id}, nil
	}
	addFakeBucket(platform, req.GetSlug(), req.GetSpec().GetBucket().GetRegion(), platform.environments[place])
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
	objects, err := s.api.platform.bucketObjects(req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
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
	objects, err := s.api.platform.bucketObjects(req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	if _, held := objects[req.GetKey()]; !held {
		return nil, connect.NewError(connect.CodeNotFound, "object not found")
	}
	// The default lifetime ends at fakeObjectTime.
	lifetime := req.GetLifetime().AsDuration()
	if req.GetLifetime() != nil && lifetime < time.Minute {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			"validation error: lifetime: must be greater than or equal to 60s and less than or equal to 604800s")
	}
	query := storeQuery(req.GetResourceId(), req.GetEnvironmentId(), req.GetKey())
	return &resourcev1.GetBucketObjectURLResponse{
		Url:       s.api.platform.baseURL + fakeStorePath + "?" + query.Encode(),
		ExpiresAt: timestamppb.New(fakeObjectTime.Add(lifetime)),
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
	objects, err := s.api.platform.bucketObjects(req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	delete(objects, req.GetKey())
	return &resourcev1.DeleteBucketObjectResponse{}, nil
}

// storeQuery is the query of a signed URL for key.
func storeQuery(bucketID, environmentID, key string) url.Values {
	return url.Values{
		storeQueryBucket: {bucketID}, storeQueryEnv: {environmentID}, "key": {key}, "X-Amz-Signature": {fakeSignature},
	}
}

// recordObjectCall authenticates and records a call of method.
func (s *fakeResourceService) recordObjectCall(ctx context.Context, method string) error {
	info, _ := connect.CallInfoForServerContext(ctx)
	_, _, err := s.api.authenticate(connect.Spec{Procedure: "/" + method}, info.RequestHeader())
	return err
}

// handleStore answers the signed URLs of the object RPCs.
func (f *fakeAPI) handleStore(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPut {
		f.handleStorePart(w, r)
		return
	}
	query := r.URL.Query()
	f.mu.Lock()
	mode := f.platform.bucket.storeMode
	objects, err := f.platform.bucketObjects(query.Get(storeQueryBucket), query.Get(storeQueryEnv))
	content := objects[query.Get("key")]
	f.mu.Unlock()
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}

	if bytes.HasPrefix(content, gzipMagic) {
		w.Header().Set("Content-Encoding", "gzip")
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(content)))
	if query.Get("X-Amz-Signature") != fakeSignature {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if mode == storeModeShort || mode == storeModeHang {
		content = content[:len(content)/2]
	}
	if _, err = w.Write(content); err != nil {
		return
	}
	if err = http.NewResponseController(w).Flush(); err != nil {
		return
	}
	f.mu.Lock()
	err = f.record(connect.Spec{Procedure: "/" + fakeStoreDownload}, "")
	f.mu.Unlock()
	if err == nil && mode == storeModeHang {
		<-r.Context().Done()
	}
}

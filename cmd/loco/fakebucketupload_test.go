package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"connectrpc.com/connect/v2"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const (
	fakeUploadPartSize = 4
	fakeStoreUpload    = "StoreUpload"
)

// fakeBucketUpload is an unfinished upload of one object.
type fakeBucketUpload struct {
	place fakeBucketPlace
	key   string
	parts map[int32][]byte
}

// bucketUpload returns the upload id names when it is one of key in the bucket and environment.
func (p *fakePlatform) bucketUpload(bucketID, environmentID, key, id string) (*fakeBucketUpload, error) {
	upload := p.bucket.uploads[id]
	place := fakeBucketPlace{bucketID: bucketID, environmentID: environmentID}
	if upload == nil || upload.place != place || upload.key != key {
		return nil, connect.NewError(connect.CodeNotFound, "upload not found")
	}
	return upload, nil
}

func (s *fakeResourceService) CreateBucketUpload(
	ctx context.Context,
	req *resourcev1.CreateBucketUploadRequest,
) (*resourcev1.CreateBucketUploadResponse, error) {
	if err := s.recordObjectCall(ctx, "CreateBucketUpload"); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	platform := s.api.platform
	if _, err := platform.bucketObjects(req.GetResourceId(), req.GetEnvironmentId()); err != nil {
		return nil, err
	}
	if platform.bucket.uploads == nil {
		platform.bucket.uploads = map[string]*fakeBucketUpload{}
	}
	id := fmt.Sprintf("upload/%d", len(s.api.calls))
	platform.bucket.uploads[id] = &fakeBucketUpload{
		place: fakeBucketPlace{bucketID: req.GetResourceId(), environmentID: req.GetEnvironmentId()},
		key:   req.GetKey(), parts: map[int32][]byte{},
	}
	return &resourcev1.CreateBucketUploadResponse{UploadId: id, PartSizeBytes: fakeUploadPartSize}, nil
}

func (s *fakeResourceService) SignBucketUploadParts(
	ctx context.Context,
	req *resourcev1.SignBucketUploadPartsRequest,
) (*resourcev1.SignBucketUploadPartsResponse, error) {
	if err := s.recordObjectCall(ctx, "SignBucketUploadParts"); err != nil {
		return nil, err
	}
	resp := &resourcev1.SignBucketUploadPartsResponse{}
	for part := range req.GetPartCount() {
		query := storeQuery(req.GetResourceId(), req.GetEnvironmentId(), req.GetKey())
		query.Set("uploadId", req.GetUploadId())
		query.Set("partNumber", strconv.Itoa(int(req.GetFirstPartNumber()+part)))
		resp.Urls = append(resp.Urls, s.api.platform.baseURL+fakeStorePath+"?"+query.Encode())
	}
	return resp, nil
}

func (s *fakeResourceService) CompleteBucketUpload(
	ctx context.Context,
	req *resourcev1.CompleteBucketUploadRequest,
) (*resourcev1.CompleteBucketUploadResponse, error) {
	if err := s.recordObjectCall(ctx, "CompleteBucketUpload"); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	platform := s.api.platform
	upload, err := platform.bucketUpload(
		req.GetResourceId(), req.GetEnvironmentId(), req.GetKey(), req.GetUploadId(),
	)
	if err != nil {
		return nil, err
	}
	objects, err := platform.bucketObjects(req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	content := []byte{}
	for part := range int32(len(upload.parts)) {
		content = append(content, upload.parts[part+1]...)
	}
	if len(upload.parts) == 0 || int64(len(content)) != req.GetSizeBytes() {
		return nil, connect.NewError(connect.CodeFailedPrecondition, "the parts do not add up")
	}
	objects[req.GetKey()] = content
	delete(platform.bucket.uploads, req.GetUploadId())
	if platform.bucket.storeMode == storeModeLoseCompletion {
		return nil, connect.NewError(connect.CodeInternal, "the answer was lost")
	}
	return &resourcev1.CompleteBucketUploadResponse{}, nil
}

func (s *fakeResourceService) AbortBucketUpload(
	ctx context.Context,
	req *resourcev1.AbortBucketUploadRequest,
) (*resourcev1.AbortBucketUploadResponse, error) {
	if err := s.recordObjectCall(ctx, "AbortBucketUpload"); err != nil {
		return nil, err
	}
	s.api.mu.Lock()
	defer s.api.mu.Unlock()
	// Deleting an upload that is gone succeeds, as in the API.
	if _, err := s.api.platform.bucketUpload(
		req.GetResourceId(), req.GetEnvironmentId(), req.GetKey(), req.GetUploadId(),
	); err == nil {
		delete(s.api.platform.bucket.uploads, req.GetUploadId())
	}
	return &resourcev1.AbortBucketUploadResponse{}, nil
}

// handleStorePart answers the signed URLs SignBucketUploadParts returns.
func (f *fakeAPI) handleStorePart(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	query := r.URL.Query()
	part, err := strconv.ParseInt(query.Get("partNumber"), 10, 32)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	release := f.platform.bucket.release
	f.mu.Unlock()
	mode, err := f.storePart(query, int32(part), body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	switch mode {
	case storeModeRefuse, storeModeRefuseOnce:
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, "<Error><Code>AccessDenied</Code></Error>")
	case storeModeHang:
		<-r.Context().Done()
	case storeModeHold:
		<-release
	default:
	}
}

// storePart records the request, stores the part unless the store refuses it, and returns the mode it met.
func (f *fakeAPI) storePart(query url.Values, part int32, body []byte) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record(connect.Spec{Procedure: "/" + fakeStoreUpload}, ""); err != nil {
		return "", err
	}
	upload, err := f.platform.bucketUpload(
		query.Get(storeQueryBucket), query.Get(storeQueryEnv), query.Get("key"), query.Get("uploadId"),
	)
	if err != nil {
		return "", err
	}
	mode := f.platform.bucket.storeMode
	switch mode {
	case storeModeRefuseOnce:
		f.platform.bucket.storeMode = storeModeOK
	case storeModeRefuse:
	default:
		upload.parts[part] = body
	}
	return mode, nil
}

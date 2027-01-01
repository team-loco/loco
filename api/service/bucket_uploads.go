package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/pkg/bucketobjects"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const (
	// maxUploadParts is the most parts S3 puts in one object.
	maxUploadParts = 10000
	// minUploadPartBytes is the part size of every object that fits in maxUploadParts of them.
	minUploadPartBytes = 64 << 20
	// uploadPartTTL is how long a part's URL accepts the start of a request.
	uploadPartTTL = 15 * time.Minute
)

var errUploadsPaused = connect.NewError(
	connect.CodeFailedPrecondition,
	"uploads are paused: the organization reached its bucket storage limit, so every bucket in it refuses uploads; "+
		"delete objects, or ask for a higher limit",
)

// CreateBucketUpload starts an upload of one object to a bucket in one environment.
func (s *ResourceServer) CreateBucketUpload(
	ctx context.Context,
	req *resourcev1.CreateBucketUploadRequest,
) (*resourcev1.CreateBucketUploadResponse, error) {
	client, target, err := s.bucketUploads(ctx, req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	uploadID, err := client.CreateUpload(ctx, req.GetKey(), req.GetContentType())
	if err != nil {
		return nil, objectError(target, err)
	}
	return &resourcev1.CreateBucketUploadResponse{
		UploadId: uploadID, PartSizeBytes: uploadPartBytes(req.GetSizeBytes()),
	}, nil
}

// uploadPartBytes is the part size that fits an object of size bytes in maxUploadParts parts.
func uploadPartBytes(size int64) int64 {
	return max(minUploadPartBytes, (size+maxUploadParts-1)/maxUploadParts)
}

// SignBucketUploadParts returns URLs that each store one part of an upload.
func (s *ResourceServer) SignBucketUploadParts(
	ctx context.Context,
	req *resourcev1.SignBucketUploadPartsRequest,
) (*resourcev1.SignBucketUploadPartsResponse, error) {
	client, _, err := s.bucketUploads(ctx, req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	expires := time.Now().Add(uploadPartTTL)
	urls, err := client.SignParts(
		ctx, req.GetKey(), req.GetUploadId(), req.GetFirstPartNumber(), req.GetPartCount(), uploadPartTTL,
	)
	if err != nil {
		return nil, fmt.Errorf("sign upload parts: %w", err)
	}
	return &resourcev1.SignBucketUploadPartsResponse{Urls: urls, ExpiresAt: timestamppb.New(expires)}, nil
}

// CompleteBucketUpload makes an object out of its uploaded parts.
func (s *ResourceServer) CompleteBucketUpload(
	ctx context.Context,
	req *resourcev1.CompleteBucketUploadRequest,
) (*resourcev1.CompleteBucketUploadResponse, error) {
	client, target, err := s.bucketUploads(ctx, req.GetResourceId(), req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	// The upload is completed and recorded even when its caller disconnects.
	ctx = context.WithoutCancel(ctx)
	if err = client.CompleteUpload(ctx, req.GetKey(), req.GetUploadId(), req.GetSizeBytes()); err != nil {
		return nil, objectError(target, err)
	}
	err = s.recordObject(ctx, audit.BucketObjectUploaded, target, map[string]any{
		fieldObjectKey: req.GetKey(), fieldObjectSize: req.GetSizeBytes(),
	})
	if err != nil {
		return nil, err
	}
	return &resourcev1.CompleteBucketUploadResponse{}, nil
}

// AbortBucketUpload deletes an unfinished upload, also while the organization's uploads are paused.
func (s *ResourceServer) AbortBucketUpload(
	ctx context.Context,
	req *resourcev1.AbortBucketUploadRequest,
) (*resourcev1.AbortBucketUploadResponse, error) {
	client, target, err := s.bucketObjects(ctx, req.GetResourceId(), req.GetEnvironmentId(), actions.UploadBucketObject)
	if err != nil {
		return nil, err
	}
	if err = client.AbortUpload(ctx, req.GetKey(), req.GetUploadId()); err != nil {
		return nil, objectError(target, err)
	}
	return &resourcev1.AbortBucketUploadResponse{}, nil
}

// bucketUploads is bucketObjects for an upload, refused while the organization is suspended or its uploads
// are paused.
func (s *ResourceServer) bucketUploads(
	ctx context.Context,
	rawResourceID, rawEnvironmentID string,
) (*bucketobjects.Client, bucketTarget, error) {
	client, target, err := s.bucketObjects(ctx, rawResourceID, rawEnvironmentID, actions.UploadBucketObject)
	if err != nil {
		return nil, bucketTarget{}, err
	}
	if err = checkOrganizationActive(ctx, s.queries, target.resource.ID); err != nil {
		return nil, bucketTarget{}, err
	}
	owner, err := s.queries.GetWorkspaceOrganizationIDByResourceID(ctx, target.resource.ID)
	if err != nil {
		return nil, bucketTarget{}, fmt.Errorf("get bucket organization: %w", err)
	}
	// An organization whose buckets were never counted has no row.
	stored, err := s.queries.GetOrgBucketStorage(ctx, owner.OrgID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, bucketTarget{}, fmt.Errorf("get organization bucket storage: %w", err)
	}
	if stored.WritesPaused {
		return nil, bucketTarget{}, errUploadsPaused
	}
	return client, target, nil
}

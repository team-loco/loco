package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	"github.com/team-loco/loco/api/pkg/bucketobjects"
	"github.com/team-loco/loco/api/pkg/converter"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// defaultObjectPage is the page size ListBucketObjects lists when the request sets none.
const defaultObjectPage = 50

// Public messages of failed object requests; the S3 cause stays private.
const (
	publicBucketNotReady = "the bucket is not ready yet; try again in a minute"
	publicObjectNotFound = "object not found"
	publicUploadNotFound = "upload not found; it was completed or aborted, or it is more than a day old"
	publicUploadSize     = "the uploaded parts do not add up to the object's size"
)

// ListBucketObjects lists one folder of a bucket in one environment.
func (s *ResourceServer) ListBucketObjects(
	ctx context.Context,
	req *resourcev1.ListBucketObjectsRequest,
) (*resourcev1.ListBucketObjectsResponse, error) {
	client, target, err := s.bucketObjects(ctx, req.GetResourceId(), req.GetEnvironmentId(), actions.ReadBucketObjects)
	if err != nil {
		return nil, err
	}
	size := req.GetPageSize()
	if size == 0 {
		size = defaultObjectPage
	}
	page, err := client.List(ctx, req.GetPrefix(), req.GetPageToken(), size)
	if err != nil {
		return nil, objectError(target, err)
	}
	response := &resourcev1.ListBucketObjectsResponse{Folders: page.Folders, NextPageToken: page.NextToken}
	for _, object := range page.Objects {
		response.Objects = append(response.Objects, &resourcev1.BucketObject{
			Key: object.Key, SizeBytes: object.Size, LastModified: timestamppb.New(object.LastModified),
		})
	}
	return response, nil
}

// GetBucketObjectURL returns a link that downloads one object until it expires, and records its key and expiry.
func (s *ResourceServer) GetBucketObjectURL(
	ctx context.Context,
	req *resourcev1.GetBucketObjectURLRequest,
) (*resourcev1.GetBucketObjectURLResponse, error) {
	client, target, err := s.bucketObjects(ctx, req.GetResourceId(), req.GetEnvironmentId(), actions.ReadBucketObjects)
	if err != nil {
		return nil, err
	}
	lifetime := cmp.Or(req.GetLifetime().AsDuration(), s.placer.config.LinkTTL)
	expires := time.Now().Add(lifetime)
	link, err := client.Link(ctx, req.GetKey(), lifetime)
	if err != nil {
		return nil, objectError(target, err)
	}
	err = s.recordObject(ctx, audit.BucketLinkCreated, target, map[string]any{
		fieldObjectKey: req.GetKey(), events.FieldExpiresAt: expires.UTC().Format(time.RFC3339),
	})
	if err != nil {
		return nil, err
	}
	return &resourcev1.GetBucketObjectURLResponse{Url: link, ExpiresAt: timestamppb.New(expires)}, nil
}

// DeleteBucketObject deletes one object of a bucket in one environment.
func (s *ResourceServer) DeleteBucketObject(
	ctx context.Context,
	req *resourcev1.DeleteBucketObjectRequest,
) (*resourcev1.DeleteBucketObjectResponse, error) {
	client, target, err := s.bucketObjects(ctx, req.GetResourceId(), req.GetEnvironmentId(), actions.DeleteBucketObject)
	if err != nil {
		return nil, err
	}
	// The object is deleted and the delete recorded even when its caller disconnects.
	ctx = context.WithoutCancel(ctx)
	if err = client.Delete(ctx, req.GetKey()); err != nil {
		return nil, objectError(target, err)
	}
	err = s.recordObject(ctx, audit.BucketObjectDeleted, target, map[string]any{fieldObjectKey: req.GetKey()})
	if err != nil {
		return nil, err
	}
	return &resourcev1.DeleteBucketObjectResponse{}, nil
}

// The data of the bucket_object audit actions.
const (
	fieldObjectKey  = "key"
	fieldObjectSize = "size_bytes"
)

// recordObject records an audit action on one object of target.
func (s *ResourceServer) recordObject(
	ctx context.Context,
	name string,
	target bucketTarget,
	data map[string]any,
) error {
	return audit.Record(ctx, s.queries, audit.Action{
		Name:          name,
		EnvironmentID: new(target.env.ID),
		ResourceID:    new(target.resource.ID),
		Target: audit.Target{
			Type: events.SubjectResource,
			ID:   new(target.resource.ID),
			Name: target.resource.Name,
		},
		Data: data,
	})
}

// bucketObjects authorizes action on the bucket and returns a client for its endpoint with its
// current keys.
func (s *ResourceServer) bucketObjects(
	ctx context.Context,
	rawResourceID, rawEnvironmentID string,
	action actions.Action,
) (*bucketobjects.Client, bucketTarget, error) {
	target, err := s.bucketTarget(ctx, rawResourceID, rawEnvironmentID, action)
	if err != nil {
		return nil, bucketTarget{}, err
	}
	config, err := resourceEnvironment(ctx, s.queries, target.resource.ID, target.env.ID)
	if err != nil {
		return nil, bucketTarget{}, err
	}
	spec, err := converter.DeserializeResourceSpec(config.Spec, target.resource.Type)
	if err != nil {
		return nil, bucketTarget{}, fmt.Errorf("decode bucket configuration: %w", err)
	}
	secret, err := s.bucketSecret(ctx, target)
	if err != nil {
		return nil, bucketTarget{}, err
	}
	client := bucketobjects.New(s.placer.config.HTTPClient, bucketobjects.Bucket{
		Endpoint: s3Endpoint(
			spec.GetBucket().GetRegion(),
			target.appDomain,
		),
		Region:          spec.GetBucket().GetRegion(),
		Name:            target.bucket.BucketName,
		AccessKeyID:     target.bucket.AccessKeyID,
		SecretAccessKey: secret,
	})
	return client, target, nil
}

// bucketSetupWindow is how long after a bucket's keys were made, at creation or rotation, its
// cluster may still be creating it or applying the keys.
const bucketSetupWindow = 5 * time.Minute

// objectError keeps the S3 cause private and tells the caller what it means. A refusal or a
// missing bucket is "not ready" only within bucketSetupWindow of its keys; later it is a failure.
func objectError(target bucketTarget, err error) error {
	settingUp := time.Since(target.bucket.KeysCreatedAt) < bucketSetupWindow
	switch {
	case errors.Is(err, bucketobjects.ErrNotFound):
		return connect.NewError(connect.CodeNotFound, publicObjectNotFound).WithCause(err)
	case errors.Is(err, bucketobjects.ErrUploadNotFound):
		return connect.NewError(connect.CodeNotFound, publicUploadNotFound).WithCause(err)
	case errors.Is(err, bucketobjects.ErrUploadSize):
		return connect.NewError(connect.CodeFailedPrecondition, publicUploadSize).WithCause(err)
	case errors.Is(err, bucketobjects.ErrNotReady) && settingUp:
		return connect.NewError(connect.CodeUnavailable, publicBucketNotReady).WithCause(err)
	}
	return fmt.Errorf("bucket request: %w", err)
}

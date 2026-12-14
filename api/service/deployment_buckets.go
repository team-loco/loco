package service

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	genDb "github.com/team-loco/loco/api/gen/db"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

// QueryDeploymentBuckets summarizes the deployments of a workspace environment the caller can read,
// per equal time bucket of the requested window.
func (s *DeploymentServer) QueryDeploymentBuckets(
	ctx context.Context,
	req *deploymentv1.QueryDeploymentBucketsRequest,
) (*deploymentv1.QueryDeploymentBucketsResponse, error) {
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	resourceIDs, err := parseIDs("resource_ids", req.GetResourceIds())
	if err != nil {
		return nil, err
	}
	if err = req.GetStartTime().CheckValid(); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "invalid start_time").WithCause(err)
	}
	if err = req.GetEndTime().CheckValid(); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "invalid end_time").WithCause(err)
	}
	readable := s.authz.ReadableEntities(p.Scopes)
	rows, err := s.queries.QueryDeploymentBuckets(ctx, genDb.QueryDeploymentBucketsParams{
		WorkspaceID:       uuid.MustParse(req.GetWorkspaceId()),
		EnvironmentID:     uuid.MustParse(req.GetEnvironmentId()),
		FilterResourceIds: resourceIDs,
		Since:             req.GetStartTime().AsTime(),
		Until:             req.GetEndTime().AsTime(),
		BucketCount:       req.GetBucketCount(),
		GroupByResource:   req.GetGroupByResource(),
		MaxResourceNames:  req.GetMaxResourceNames(),
		MaxDeployments:    req.GetMaxDeployments(),
		SystemRead:        readable.System,
		OrganizationIds:   readable.Organizations,
		WorkspaceIds:      readable.Workspaces,
		ResourceIds:       readable.Resources,
	})
	if err != nil {
		return nil, fmt.Errorf("query deployment buckets: %w", err)
	}
	buckets := make([]*deploymentv1.DeploymentBucket, 0, len(rows))
	for _, row := range rows {
		bucket, convErr := deploymentBucketToProto(row, req.GetGroupByResource())
		if convErr != nil {
			return nil, convErr
		}
		buckets = append(buckets, bucket)
	}
	return &deploymentv1.QueryDeploymentBucketsResponse{Buckets: buckets}, nil
}

func deploymentBucketToProto(
	row genDb.QueryDeploymentBucketsRow,
	grouped bool,
) (*deploymentv1.DeploymentBucket, error) {
	var counts map[genDb.DeploymentStatus]int32
	if err := json.Unmarshal(row.StatusCounts, &counts); err != nil {
		return nil, fmt.Errorf("decode status counts of bucket %d: %w", row.Bucket, err)
	}
	statusCounts := make([]*deploymentv1.DeploymentStatusCount, 0, len(counts))
	for status, count := range counts {
		statusCounts = append(statusCounts, &deploymentv1.DeploymentStatusCount{
			Status: deploymentStatuses[status],
			Count:  count,
		})
	}
	slices.SortFunc(statusCounts, func(a, b *deploymentv1.DeploymentStatusCount) int {
		return cmp.Compare(a.GetStatus(), b.GetStatus())
	})
	bucket := &deploymentv1.DeploymentBucket{
		Index:           row.Bucket,
		DeploymentCount: row.DeploymentCount,
		MeanCreatedAt:   timestamppb.New(row.MeanCreatedAt),
		StatusCounts:    statusCounts,
		ResourceCount:   row.ResourceCount,
		ResourceNames:   row.ResourceNames,
	}
	var recent []bucketDeployment
	if err := json.Unmarshal(row.Deployments, &recent); err != nil {
		return nil, fmt.Errorf("decode deployments of bucket %d: %w", row.Bucket, err)
	}
	for _, d := range recent {
		bucket.Deployments = append(bucket.Deployments, &deploymentv1.DeploymentBucketEntry{
			Id:           d.ID.String(),
			ResourceId:   d.ResourceID.String(),
			ResourceName: d.ResourceName,
			Status:       deploymentStatuses[d.Status],
			CreatedAt:    timestamppb.New(d.CreatedAt),
			Image:        d.Image,
		})
	}
	if grouped {
		bucket.ResourceId = row.GroupID.String()
	}
	if row.DeploymentCount == 1 {
		bucket.OnlyDeployment = &deploymentv1.DeploymentBucketEntry{
			Id:           row.LatestID.String(),
			ResourceId:   row.LatestResourceID.String(),
			ResourceName: row.LatestResourceName,
			Status:       deploymentStatuses[row.LatestStatus],
			CreatedAt:    timestamppb.New(row.LatestCreatedAt),
			Image:        row.LatestImage,
		}
	}
	return bucket, nil
}

// bucketDeployment is one element of the deployments column of QueryDeploymentBuckets.
type bucketDeployment struct {
	ID           uuid.UUID              `json:"id"`
	ResourceID   uuid.UUID              `json:"resource_id"`
	ResourceName string                 `json:"resource_name"`
	Status       genDb.DeploymentStatus `json:"status"`
	CreatedAt    time.Time              `json:"created_at"`
	Image        string                 `json:"image"`
}

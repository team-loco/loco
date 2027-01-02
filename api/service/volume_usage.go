package service

import (
	"context"
	"fmt"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	genDb "github.com/team-loco/loco/api/gen/db"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

// volumeUsageHistory is how far back ListVolumeUsage looks for a volume's last measurement.
const volumeUsageHistory = 30 * 24 * time.Hour

// ListVolumeUsage returns the last measured usage of the volumes the caller can read.
func (s *ResourceServer) ListVolumeUsage(
	ctx context.Context,
	req *resourcev1.ListVolumeUsageRequest,
) (*resourcev1.ListVolumeUsageResponse, error) {
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	resourceIDs, err := parseIDs("resource_ids", req.GetResourceIds())
	if err != nil {
		return nil, err
	}
	environmentID := uuid.MustParse(req.GetEnvironmentId())
	systemRead, err := s.systemReadsEnvironment(ctx, p, environmentID)
	if err != nil {
		return nil, err
	}
	readable := s.authz.ReadableEntities(p.Scopes)
	volumes, err := s.queries.ListReadableVolumes(ctx, genDb.ListReadableVolumesParams{
		EnvironmentID:     environmentID,
		FilterResourceIds: resourceIDs,
		SystemRead:        systemRead,
		OrganizationIds:   readable.Organizations,
		WorkspaceIds:      readable.Workspaces,
		ResourceIds:       readable.Resources,
	})
	if err != nil {
		return nil, fmt.Errorf("list volumes: %w", err)
	}
	if len(volumes) == 0 {
		return &resourcev1.ListVolumeUsageResponse{}, nil
	}
	ids := make([]string, 0, len(volumes))
	for _, volume := range volumes {
		ids = append(ids, volume.ID.String())
	}
	// An environment belongs to one workspace, so every volume in it does.
	usage, err := s.lastVolumeUsage(ctx, volumes[0].WorkspaceID, environmentID, ids)
	if err != nil {
		return nil, err
	}
	return &resourcev1.ListVolumeUsageResponse{Volumes: usage}, nil
}

// lastVolumeUsage returns the last measurement of each of the environment's volumes that has one.
func (s *ResourceServer) lastVolumeUsage(
	ctx context.Context,
	workspaceID, environmentID uuid.UUID,
	ids []string,
) ([]*resourcev1.VolumeUsage, error) {
	if s.clickhouse == nil {
		return nil, rpcerr.New(connect.CodeUnavailable, errObservabilityUnavailable)
	}
	usage, err := s.clickhouse.LastVolumeUsage(
		ctx, workspaceID.String(), environmentID.String(), ids, time.Now().Add(-volumeUsageHistory),
	)
	if err != nil {
		return nil, err
	}
	measured := make([]*resourcev1.VolumeUsage, 0, len(usage))
	for _, volume := range usage {
		measured = append(measured, &resourcev1.VolumeUsage{
			ResourceId:    volume.ResourceID,
			UsedBytes:     volume.UsedBytes,
			CapacityBytes: volume.CapacityBytes,
			MeasuredAt:    timestamppb.New(volume.MeasuredAt),
		})
	}
	return measured, nil
}

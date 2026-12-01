package service

import (
	"context"
	"fmt"

	"google.golang.org/protobuf/types/known/timestamppb"

	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	"github.com/team-loco/loco/internal/systemtenant"
)

// ListTelemetryFreshness reports, for the control plane and every cluster not removed, the newest system
// telemetry stored from it and the newest of each of its collectors' own metrics in the range.
func (s *ClusterAdminServer) ListTelemetryFreshness(
	ctx context.Context,
	req *clusterv1.ListTelemetryFreshnessRequest,
) (*clusterv1.ListTelemetryFreshnessResponse, error) {
	if err := s.allocationRead(ctx, req); err != nil {
		return nil, err
	}
	rows, err := s.queries.ListAdminClusters(ctx)
	if err != nil {
		return nil, fmt.Errorf("list clusters: %w", err)
	}
	latest, err := s.clickhouse.ClusterFreshness(ctx)
	if err != nil {
		return nil, err
	}
	collectors, err := s.clickhouse.CollectorFreshness(ctx, req.GetStartTime().AsTime(), req.GetEndTime().AsTime())
	if err != nil {
		return nil, err
	}
	clusters := []*clusterv1.ClusterFreshness{{ClusterId: systemtenant.ControlPlaneClusterID}}
	for _, row := range rows {
		if row.RemovedAt == nil {
			clusters = append(clusters, &clusterv1.ClusterFreshness{ClusterId: row.ID.String()})
		}
	}
	byID := make(map[string]*clusterv1.ClusterFreshness, len(clusters))
	for _, cluster := range clusters {
		byID[cluster.GetClusterId()] = cluster
		if at, ok := latest[cluster.GetClusterId()]; ok {
			cluster.LastReceivedAt = timestamppb.New(at)
		}
	}
	for _, collector := range collectors {
		if cluster, ok := byID[collector.Cluster]; ok {
			cluster.Collectors = append(cluster.Collectors, &clusterv1.CollectorFreshness{
				Component: collector.Component, Pod: collector.Pod, LastReceivedAt: timestamppb.New(collector.At),
			})
		}
	}
	return &clusterv1.ListTelemetryFreshnessResponse{Clusters: clusters}, nil
}

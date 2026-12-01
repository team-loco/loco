package service

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	"github.com/team-loco/loco/internal/systemtenant"
)

const (
	// freshnessClockSkew is how far ahead of the API's clock a stored metric's time may be and still count.
	freshnessClockSkew = 5 * time.Minute
	// freshnessStaleIntervals is how many collection intervals without a new metric make a cluster stale.
	freshnessStaleIntervals = 3
)

// ListTelemetryFreshness reports when Loco last stored system telemetry from the control plane and every
// cluster not removed, or from the one cluster the request names.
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
	ids := []string{systemtenant.ControlPlaneClusterID}
	for _, row := range rows {
		if row.RemovedAt == nil {
			ids = append(ids, row.ID.String())
		}
	}
	only := canonicalID(req.GetClusterId())
	latest, err := s.clickhouse.ClusterFreshness(ctx, only, freshnessClockSkew)
	if err != nil {
		return nil, err
	}
	response := &clusterv1.ListTelemetryFreshnessResponse{}
	for _, id := range ids {
		if only != "" && id != only {
			continue
		}
		cluster := &clusterv1.ClusterFreshness{ClusterId: id}
		if freshness, ok := latest[id]; ok {
			cluster.LastReceivedAt = timestamppb.New(freshness.At)
			cluster.Stale = freshness.Interval > 0 &&
				time.Since(freshness.At) > freshnessStaleIntervals*freshness.Interval
		}
		response.Clusters = append(response.Clusters, cluster)
	}
	return response, nil
}

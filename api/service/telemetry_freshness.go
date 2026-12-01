package service

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	ch "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/systemtenant"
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
	latest, err := s.clickhouse.ClusterFreshness(ctx, only)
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
			cluster.Stale = freshness.Stale(time.Now())
		}
		response.Clusters = append(response.Clusters, cluster)
	}
	return response, nil
}

// ListCollectorFreshness counts the reporting, stale and missing collectors of the control plane and every
// cluster not removed that reports a collection interval, against the nodes its agent last listed.
func (s *ClusterAdminServer) ListCollectorFreshness(
	ctx context.Context,
	req *clusterv1.ListCollectorFreshnessRequest,
) (*clusterv1.ListCollectorFreshnessResponse, error) {
	if err := s.allocationRead(ctx, req); err != nil {
		return nil, err
	}
	rows, err := s.queries.ListAdminClusters(ctx)
	if err != nil {
		return nil, fmt.Errorf("list clusters: %w", err)
	}
	latest, err := s.clickhouse.ClusterFreshness(ctx, "")
	if err != nil {
		return nil, err
	}
	ids := []string{systemtenant.ControlPlaneClusterID}
	var registered []uuid.UUID
	for _, row := range rows {
		if row.RemovedAt == nil {
			ids = append(ids, row.ID.String())
			registered = append(registered, row.ID)
		}
	}
	reported, err := s.queries.ListReportedNodes(ctx, registered)
	if err != nil {
		return nil, fmt.Errorf("list reported nodes: %w", err)
	}
	nodes := map[string][]ch.ListedNode{}
	for _, row := range reported {
		id := row.ClusterID.String()
		nodes[id] = append(nodes[id], ch.ListedNode{Name: row.Name, ReadySince: row.ReadySince})
	}
	var clusters []ch.CollectorCluster
	for _, id := range ids {
		if interval := latest[id].Interval; interval > 0 {
			clusters = append(clusters, ch.CollectorCluster{ID: id, Interval: interval, Nodes: nodes[id]})
		}
	}
	collectors, err := s.clickhouse.CollectorFreshness(ctx, clusters)
	if err != nil {
		return nil, err
	}
	response := &clusterv1.ListCollectorFreshnessResponse{}
	for _, id := range ids {
		c := collectors[id]
		response.Clusters = append(response.Clusters, &clusterv1.CollectorFreshness{
			ClusterId:           id,
			CollectorsReporting: c.Reporting,
			StaleCollectorCount: c.StaleCount,
			StaleCollectors:     c.Stale,
			MissingNodeCount:    c.MissingCount,
			MissingNodes:        c.Missing,
		})
	}
	return response, nil
}

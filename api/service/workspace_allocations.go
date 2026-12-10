package service

import (
	"context"
	"errors"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	genDb "github.com/team-loco/loco/api/gen/db"
	capacityv1 "github.com/team-loco/loco/gen/go/loco/capacity/v1"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	ch "github.com/team-loco/loco/internal/clickhouse"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const workspaceAllocationPage = 25

func allocationClusters(ctx context.Context, queries genDb.Querier) ([]string, error) {
	rows, err := queries.ListAdminClusters(ctx)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, r := range rows {
		if r.RemovedAt == nil {
			out = append(out, r.ID.String())
		}
	}
	return out, nil
}

func allocationCoverage(samples []ch.CapacitySample, total int) *capacityv1.AllocationCoverage {
	out := &capacityv1.AllocationCoverage{
		ReportingClusters: int32(len(samples)),
		MissingClusters:   int32(total - len(samples)),
	}
	for _, sample := range samples {
		if sample.Stale() {
			out.StaleClusters++
		}
		if out.GetOldestReportedAt() == nil || sample.At.Before(out.GetOldestReportedAt().AsTime()) {
			out.OldestReportedAt = timestamppb.New(sample.At)
		}
	}
	return out
}

func (s *ClusterAdminServer) ListWorkspaceAllocations(
	ctx context.Context,
	req *clusterv1.ListWorkspaceAllocationsRequest,
) (*clusterv1.ListWorkspaceAllocationsResponse, error) {
	if err := s.allocationRead(ctx, req); err != nil {
		return nil, err
	}
	org := uuid.MustParse(req.GetOrgId())
	if _, err := s.queries.GetOrgByID(ctx, org); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, connect.NewError(connect.CodeNotFound, "organization not found")
		}
		return nil, err
	}
	metadata, err := s.queries.ListAllocationWorkspaces(
		ctx,
		genDb.ListAllocationWorkspacesParams{OrgID: &org, Query: req.GetQuery()},
	)
	if err != nil {
		return nil, err
	}
	clusters, err := allocationClusters(ctx, s.queries)
	if err != nil {
		return nil, err
	}
	rank := ch.CapacityRank{
		Keys:      make([]string, 0, len(metadata)),
		Names:     make([]string, 0, len(metadata)),
		Memory:    req.GetMemory(),
		Builds:    true,
		Ascending: req.GetAscending(),
		Limit:     workspaceAllocationPage,
		Offset:    int(req.GetPage()) * workspaceAllocationPage,
	}
	byID := map[string]genDb.ListAllocationWorkspacesRow{}
	for _, row := range metadata {
		rank.Keys = append(rank.Keys, row.ID.String())
		rank.Names = append(rank.Names, row.Name)
		byID[row.ID.String()] = row
	}
	samples, err := s.clickhouse.CapacitySamples(ctx, clusters)
	if err != nil {
		return nil, err
	}
	totals, err := s.clickhouse.CapacityRanked(
		ctx,
		samples,
		ch.CapacityScope{Group: ch.CapacityByWorkspace, Workspaces: rank.Keys},
		rank,
	)
	if err != nil {
		return nil, err
	}
	out := &clusterv1.ListWorkspaceAllocationsResponse{
		Coverage: allocationCoverage(samples, len(clusters)),
		Memory:   req.GetMemory(),
	}
	for _, total := range totals {
		row := byID[total.Workspace]
		out.Workspaces = append(
			out.Workspaces,
			&clusterv1.WorkspaceAllocation{
				WorkspaceId:   total.Workspace,
				Name:          row.Name,
				OrgId:         org.String(),
				ResourceCount: row.ResourceCount,
				CpuMillicores: total.CPU + total.BuildCPU,
				MemoryBytes:   total.Memory + total.BuildMemory,
			},
		)
	}
	if len(metadata) > 0 {
		out.TotalCount = metadata[0].TotalCount
	}
	return out, nil
}

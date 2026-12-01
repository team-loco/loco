package service

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
)

// ListOrgTelemetryStorage sums each workspace's estimated telemetry storage into its organization and lists the
// largest organizations. Workspaces without a row, such as Loco's own tenant and deleted workspaces whose telemetry
// waits for its purge, count toward none.
func (s *ClusterAdminServer) ListOrgTelemetryStorage(
	ctx context.Context,
	req *clusterv1.ListOrgTelemetryStorageRequest,
) (*clusterv1.ListOrgTelemetryStorageResponse, error) {
	if err := s.allocationRead(ctx, req); err != nil {
		return nil, err
	}
	workspaces, err := s.clickhouse.WorkspaceStorage(ctx)
	if err != nil {
		return nil, err
	}
	bytes := map[uuid.UUID]float64{}
	for workspace, stored := range workspaces {
		if id, parseErr := uuid.Parse(workspace); parseErr == nil {
			bytes[id] += stored
		}
	}
	if len(bytes) == 0 {
		// No IDs would list every workspace.
		return &clusterv1.ListOrgTelemetryStorageResponse{}, nil
	}
	rows, err := s.queries.ListAllocationWorkspaces(ctx, genDb.ListAllocationWorkspacesParams{
		Ids: slices.Collect(maps.Keys(bytes)),
	})
	if err != nil {
		return nil, fmt.Errorf("list workspaces: %w", err)
	}
	orgs := map[uuid.UUID]*clusterv1.OrgTelemetryStorage{}
	for _, row := range rows {
		org, ok := orgs[row.OrgID]
		if !ok {
			org = &clusterv1.OrgTelemetryStorage{OrgId: row.OrgID.String(), OrgName: row.OrgName}
			orgs[row.OrgID] = org
		}
		org.Bytes += int64(bytes[row.ID])
	}
	largest := slices.SortedFunc(maps.Values(orgs), func(a, b *clusterv1.OrgTelemetryStorage) int {
		return cmp.Or(cmp.Compare(b.GetBytes(), a.GetBytes()), cmp.Compare(a.GetOrgId(), b.GetOrgId()))
	})
	return &clusterv1.ListOrgTelemetryStorageResponse{Orgs: largest[:min(len(largest), int(req.GetLimit()))]}, nil
}

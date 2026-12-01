package service

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
)

// orgTelemetryStorageLimit is how many organizations ListOrgTelemetryStorage returns.
const orgTelemetryStorageLimit = 20

// ListOrgTelemetryStorage lists the organizations whose telemetry takes the most ClickHouse disk, largest first.
func (s *ClusterAdminServer) ListOrgTelemetryStorage(
	ctx context.Context,
	req *clusterv1.ListOrgTelemetryStorageRequest,
) (*clusterv1.ListOrgTelemetryStorageResponse, error) {
	if err := s.allocationRead(ctx, req); err != nil {
		return nil, err
	}
	response, err := s.clickhouse.OrgStorage(ctx, orgTelemetryStorageLimit)
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for _, org := range response.GetOrgs() {
		if id, parseErr := uuid.Parse(org.GetOrgId()); parseErr == nil {
			ids = append(ids, id)
		}
	}
	rows, err := s.queries.ListOrgSummariesByIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list organization names: %w", err)
	}
	names := make(map[string]string, len(rows))
	for _, row := range rows {
		names[row.Organization.ID.String()] = row.Organization.Name
	}
	for _, org := range response.GetOrgs() {
		org.Name = names[org.GetOrgId()]
	}
	return response, nil
}

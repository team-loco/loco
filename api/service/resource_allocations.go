package service

import (
	"context"

	"buf.build/go/protovalidate"
	"connectrpc.com/connect/v2"
	genDb "github.com/team-loco/loco/api/gen/db"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	ch "github.com/team-loco/loco/internal/clickhouse"
	"golang.org/x/sync/errgroup"
)

func (s *ResourceServer) ListResourceAllocations(
	ctx context.Context,
	req *resourcev1.ListResourceAllocationsRequest,
) (*resourcev1.ListResourceAllocationsResponse, error) {
	if err := protovalidate.Validate(req); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "invalid resource allocation query").WithCause(err)
	}
	workspace, err := parseID("workspace_id", req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	readable, err := readableWorkspaceResources(ctx, s.authz, s.queries, workspace)
	if err != nil {
		return nil, err
	}
	ids, err := requestedResources(readable, req.GetResourceIds())
	if err != nil {
		return nil, err
	}
	environmentID, err := s.workspaceEnvironment(ctx, workspace, "environment_id", req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	// The telemetry filter compares canonical UUID strings.
	environment := ""
	if environmentID != nil {
		environment = environmentID.String()
	}
	if s.clickhouse == nil {
		return nil, connect.NewError(connect.CodeUnavailable, "ClickHouse telemetry is not configured")
	}
	metadata, err := s.queries.ListAllocationResources(
		ctx,
		genDb.ListAllocationResourcesParams{WorkspaceID: &workspace, Ids: ids, Query: req.GetQuery()},
	)
	if err != nil {
		return nil, err
	}
	clusters, err := allocationClusters(ctx, s.queries)
	if err != nil {
		return nil, err
	}
	size := int(req.GetPageSize())
	if size == 0 {
		size = 25
	}
	rank := ch.CapacityRank{
		Keys:      make([]string, 0, len(metadata)),
		Names:     make([]string, 0, len(metadata)),
		Memory:    req.GetMemory(),
		Ascending: req.GetAscending(),
		Limit:     size,
		Offset:    int(req.GetPage()) * size,
	}
	names := map[string]string{}
	for _, row := range metadata {
		rank.Keys = append(rank.Keys, row.ID.String())
		rank.Names = append(rank.Names, row.Name)
		names[row.ID.String()] = row.Name
	}
	scope := ch.CapacityScope{
		Group:       ch.CapacityByResource,
		Workspace:   workspace.String(),
		Environment: environment,
		Resources:   rank.Keys,
	}
	samples, err := s.clickhouse.CapacitySamples(ctx, clusters)
	if err != nil {
		return nil, err
	}
	// Builds cover every resource the caller can read, regardless of the requested IDs and page.
	buildScope := ch.CapacityScope{Group: ch.CapacityByWorkspace, Workspace: workspace.String()}
	if readable != nil {
		buildScope.Resources = make([]string, 0, len(readable))
		for _, id := range readable {
			buildScope.Resources = append(buildScope.Resources, id.String())
		}
	}
	var totals, builds []ch.CapacityTotals
	group, groupCtx := errgroup.WithContext(ctx)
	group.Go(func() (err error) {
		totals, err = s.clickhouse.CapacityRanked(groupCtx, samples, scope, rank)
		return err
	})
	group.Go(func() (err error) {
		builds, err = s.clickhouse.CapacityInventory(groupCtx, samples, buildScope)
		return err
	})
	if err = group.Wait(); err != nil {
		return nil, err
	}
	out := &resourcev1.ListResourceAllocationsResponse{
		Resources:     make([]*resourcev1.ResourceReservation, 0, len(totals)),
		WorkspaceId:   workspace.String(),
		EnvironmentId: environment,
		Memory:        req.GetMemory(),
		Coverage:      allocationCoverage(samples, len(clusters)),
	}
	for _, total := range totals {
		out.Resources = append(out.Resources, &resourcev1.ResourceReservation{
			ResourceId:    total.Resource,
			Name:          names[total.Resource],
			CpuMillicores: total.CPU,
			MemoryBytes:   total.Memory,
		})
	}
	for _, total := range builds {
		out.WorkspaceBuildCpuMillicores += total.BuildCPU
		out.WorkspaceBuildMemoryBytes += total.BuildMemory
	}
	if len(metadata) > 0 {
		out.TotalCount = metadata[0].TotalCount
	}
	return out, nil
}

package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"buf.build/go/protovalidate"
	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/authz/actions"
	genDb "github.com/team-loco/loco/api/gen/db"
	capacityv1 "github.com/team-loco/loco/gen/go/loco/capacity/v1"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	ch "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/systemtenant"
)

const clusterNodePage = 10

const allocationKindResource = "resource"
const allocationKindNamespace = "namespace"
const noResourceName = "No resource"

func (s *ClusterAdminServer) allocationRead(ctx context.Context, req proto.Message) error {
	if err := authorizeSystem(ctx, s.authz, actions.ListClusters); err != nil {
		return err
	}
	if err := protovalidate.Validate(req); err != nil {
		return connect.NewError(connect.CodeInvalidArgument, "invalid allocation query").WithCause(err)
	}
	if s.clickhouse == nil {
		return connect.NewError(connect.CodeUnavailable, "ClickHouse telemetry is not configured")
	}
	return nil
}

func capacitySample(s *ch.CapacitySample) *capacityv1.AllocationSample {
	return &capacityv1.AllocationSample{Id: s.ID(), ReportedAt: timestamppb.New(s.At), Stale: s.Stale()}
}

func clusterNodeResponse(sample *ch.CapacitySample, nodes []ch.NodeCapacity) *clusterv1.ListClusterNodesResponse {
	out := &clusterv1.ListClusterNodesResponse{TotalCount: int32(len(nodes))}
	if sample != nil {
		out.Sample = capacitySample(sample)
	}
	for _, node := range nodes {
		n := &clusterv1.NodeCapacity{
			Name:                     node.Name,
			Ready:                    node.Ready,
			CpuMillicoresAllocatable: node.CPU,
			MemoryBytesAllocatable:   node.Memory,
			CapacityStale:            node.Stale,
			CpuMillicoresRequested:   node.RequestedCPU,
			MemoryBytesRequested:     node.RequestedMemory,
			ResourceCount:            node.Resources,
		}
		if !node.At.IsZero() {
			n.CapacityReportedAt = timestamppb.New(node.At)
		}
		out.Nodes = append(out.Nodes, n)
	}
	return out
}

func (s *ClusterAdminServer) ListClusterNodes(
	ctx context.Context,
	req *clusterv1.ListClusterNodesRequest,
) (*clusterv1.ListClusterNodesResponse, error) {
	if err := s.allocationRead(ctx, req); err != nil {
		return nil, err
	}
	cluster := canonicalID(req.GetClusterId())
	if cluster != systemtenant.ControlPlaneClusterID {
		if _, err := s.queries.GetClusterByID(ctx, uuid.MustParse(cluster)); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, connect.NewError(connect.CodeNotFound, "cluster not found")
			}
			return nil, err
		}
	}
	page, err := s.clickhouse.CapacityNodes(
		ctx,
		cluster,
		req.GetQuery(),
		req.GetMemory(),
		clusterNodePage,
		int(req.GetPage())*clusterNodePage,
	)
	if err != nil {
		return nil, err
	}
	out := clusterNodeResponse(page.Sample, page.Nodes)
	out.TotalCount = int32(page.Total)
	return out, nil
}

func (s *ClusterAdminServer) GetNodeAllocations(
	ctx context.Context,
	req *clusterv1.GetNodeAllocationsRequest,
) (*clusterv1.GetNodeAllocationsResponse, error) {
	if err := s.allocationRead(ctx, req); err != nil {
		return nil, err
	}
	workspace := canonicalID(req.GetWorkspaceId())
	sample, err := s.clickhouse.CapacitySampleAt(ctx, canonicalID(req.GetClusterId()), req.GetSampleId())
	if errors.Is(err, ch.ErrCapacitySampleID) {
		return nil, connect.NewError(connect.CodeInvalidArgument, "invalid capacity sample ID")
	}
	if errors.Is(err, ch.ErrCapacitySampleUnavailable) {
		return nil, connect.NewError(connect.CodeAborted, "capacity collection unavailable; refresh the node list")
	}
	if err != nil {
		return nil, err
	}
	var node ch.NodeCapacity
	var native bool
	if req.GetNode() == "" {
		node, native, err = s.clickhouse.CapacityClusterNative(ctx, sample)
	} else {
		node, native, err = s.clickhouse.CapacityNodeNative(ctx, sample.Cluster, req.GetNode())
	}
	if err != nil {
		return nil, err
	}
	matches, err := s.matchingConsumers(ctx, workspace, req.GetQuery())
	if err != nil {
		return nil, err
	}
	var nameIDs, names []string
	if req.GetSort() == updateNameField && workspace != "" {
		nameIDs, names = []string{""}, []string{noResourceName}
		if workspaceID, parseErr := uuid.Parse(workspace); parseErr == nil {
			rows, readErr := s.queries.ListAllocationResources(ctx,
				genDb.ListAllocationResourcesParams{WorkspaceID: &workspaceID})
			if readErr != nil {
				return nil, readErr
			}
			for _, row := range rows {
				nameIDs = append(nameIDs, row.ID.String())
				names = append(names, row.Name)
			}
		}
	}
	page, err := s.clickhouse.CapacityConsumers(ctx, sample, ch.CapacityConsumerQuery{
		Node:      req.GetNode(),
		Namespace: req.GetNamespace(),
		Sort:      req.GetSort(),
		NameIDs:   nameIDs, Names: names,
		Ascending:     req.GetAscending(),
		Workspace:     workspace,
		Memory:        req.GetMemory(),
		RemainderOnly: req.GetRemainderOnly(),
		Search:        req.GetQuery(),
		Matches:       matches,
		Limit:         consumerPage,
		Offset:        int(req.GetPage()) * consumerPage,
	})
	if err != nil {
		return nil, err
	}
	if !native && len(page.Top) == 0 {
		return nil, connect.NewError(connect.CodeNotFound, "node not found in telemetry")
	}
	node.RequestedCPU, node.RequestedMemory, node.Resources = page.NodeCPU, page.NodeMemory, page.NodeResources
	out := &clusterv1.GetNodeAllocationsResponse{
		Sample:        capacitySample(&sample),
		Node:          clusterNodeResponse(&sample, []ch.NodeCapacity{node}).GetNodes()[0],
		Memory:        req.GetMemory(),
		Namespace:     req.GetNamespace(),
		WorkspaceId:   workspace,
		RemainderOnly: req.GetRemainderOnly(),
		TotalCount:    int32(page.Total),
	}
	listed := append(append([]ch.CapacityTotals{}, page.Top...), page.Consumers...)
	consumers, err := s.allocationConsumers(ctx, listed, workspace)
	if err != nil {
		return nil, err
	}
	if workspace != "" {
		if err = s.nameWorkspace(ctx, out, consumers); err != nil {
			return nil, err
		}
	}
	if req.GetNamespace() != "" {
		for _, consumer := range consumers {
			consumer.Kind = "pod"
			consumer.Name = strings.TrimPrefix(consumer.GetId(), req.GetNamespace()+"/")
			consumer.ResourceLinkAvailable = false
		}
	}
	out.Top = consumers[:len(page.Top)]
	out.Consumers = consumers[len(page.Top):]
	if page.Remainder != nil {
		out.Remainder = &clusterv1.AllocationConsumer{
			Id:            "other",
			Name:          fmt.Sprintf("%d other", page.RemainderMembers),
			Kind:          "other",
			CpuMillicores: page.Remainder.CPU,
			MemoryBytes:   page.Remainder.Memory,
			ResourceCount: page.Remainder.Resources,
			Pods:          page.Remainder.Pods,
		}
	}
	return out, nil
}

const consumerPage = 10

// matchingConsumers resolves a search to the IDs of the workspace's resources whose names match it.
// It is nil without a search and at the node level, where the search matches namespace names.
func (s *ClusterAdminServer) matchingConsumers(ctx context.Context, workspace, query string) ([]string, error) {
	if query == "" || workspace == "" {
		return nil, nil
	}
	ids := []string{}
	if strings.Contains(strings.ToLower(noResourceName), strings.ToLower(query)) {
		ids = append(ids, "")
	}
	// Resources of an opaque, non-UUID workspace have no names to match.
	if workspaceID, parseErr := uuid.Parse(workspace); parseErr == nil {
		rows, err := s.queries.ListAllocationResources(
			ctx,
			genDb.ListAllocationResourcesParams{WorkspaceID: &workspaceID, Query: query},
		)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			ids = append(ids, row.ID.String())
		}
	}
	return ids, nil
}

// nameWorkspace names the selected workspace and links its resources to its organization.
func (s *ClusterAdminServer) nameWorkspace(
	ctx context.Context,
	out *clusterv1.GetNodeAllocationsResponse,
	consumers []*clusterv1.AllocationConsumer,
) error {
	out.WorkspaceName = out.GetWorkspaceId()
	// An opaque, non-UUID workspace has no record and keeps its ID as its name.
	workspaceID, parseErr := uuid.Parse(out.GetWorkspaceId())
	if parseErr != nil {
		workspaceID = uuid.Nil
	}
	ws, err := s.queries.GetWorkspaceByIDQuery(ctx, workspaceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	out.WorkspaceName = ws.Name
	for _, consumer := range consumers {
		consumer.OrgId = ws.OrgID.String()
		consumer.OrgName = ws.OrgName
		consumer.OrgLinkAvailable = true
	}
	return nil
}

func (s *ClusterAdminServer) allocationConsumers(
	ctx context.Context,
	totals []ch.CapacityTotals,
	workspace string,
) ([]*clusterv1.AllocationConsumer, error) {
	ids := []uuid.UUID{}
	for _, r := range totals {
		raw := r.Workspace
		if workspace != "" {
			raw = r.Resource
		}
		if raw != "" {
			if id, err := uuid.Parse(raw); err == nil {
				ids = append(ids, id)
			}
		}
	}
	names := map[string]string{}
	workspaceNames := map[string]string{}
	orgNames := map[string]string{}
	orgIDs := map[string]string{}
	if workspace == "" {
		rows, err := s.queries.ListAllocationWorkspaces(ctx, genDb.ListAllocationWorkspacesParams{Ids: ids})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			workspaceNames[r.ID.String()] = r.Name
			orgIDs[r.ID.String()] = r.OrgID.String()
			orgNames[r.OrgID.String()] = r.OrgName
		}
	} else if workspaceID, parseErr := uuid.Parse(workspace); parseErr == nil {
		rows, err := s.queries.ListAllocationResources(
			ctx,
			genDb.ListAllocationResourcesParams{WorkspaceID: &workspaceID, Ids: ids},
		)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			names[r.ID.String()] = r.Name
			orgIDs[workspace] = r.OrgID.String()
		}
	}
	out := make([]*clusterv1.AllocationConsumer, 0, len(totals))
	for _, r := range totals {
		kind, name := allocationKindNamespace, r.Resource
		if workspace != "" {
			kind, name = allocationKindResource, cmp.Or(names[r.Resource], r.Resource, noResourceName)
		}
		_, recorded := names[r.Resource]
		orgID := cmp.Or(orgIDs[r.Workspace], r.Organization)
		_, orgExists := orgNames[orgID]
		out = append(
			out,
			&clusterv1.AllocationConsumer{
				Id:                    r.Resource,
				Name:                  name,
				Kind:                  kind,
				OrgId:                 orgID,
				OrgName:               orgNames[orgID],
				WorkspaceId:           r.Workspace,
				WorkspaceName:         workspaceNames[r.Workspace],
				CpuMillicores:         r.CPU + r.BuildCPU,
				MemoryBytes:           r.Memory + r.BuildMemory,
				ResourceCount:         r.Resources,
				Pods:                  r.Pods,
				ResourceLinkAvailable: recorded,
				OrgLinkAvailable:      orgExists,
			},
		)
	}
	return out, nil
}

// canonicalID gives a UUID in the lowercase form telemetry stores; any other ID stays as given.
func canonicalID(raw string) string {
	if id, err := uuid.Parse(raw); err == nil {
		return id.String()
	}
	return raw
}

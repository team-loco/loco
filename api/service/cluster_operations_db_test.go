package service

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/capacity"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

func operationsServer(f *deployFixture) *ClusterAdminServer {
	cfg := testAgentConfig()
	return NewClusterAdminServer(f.pool, f.queries, cfg.JoinTokenTTL, cfg.JoinTokenMaxTTL, testHeartbeatInterval, nil)
}

func capacityOf(t *testing.T, f *deployFixture) *clusterv1.ClusterCapacity {
	t.Helper()
	response, err := operationsServer(f).ListClusters(systemAdminContext(t), &clusterv1.ListClustersRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, cluster := range response.GetClusters() {
		if cluster.GetId() == f.clusterID.String() {
			return cluster.GetCapacity()
		}
	}
	t.Fatal("fixture cluster missing")
	return nil
}

func TestClusterCapacityKeepsTheLastSuccessfulSnapshot(t *testing.T) {
	t.Parallel()
	f := newSilentDeployFixture(t)
	if got := capacityOf(t, f); got != nil {
		t.Fatalf("unreported capacity = %v", got)
	}
	heartbeat := healthyHeartbeat()
	heartbeat.Capacity = &agentv1.AgentCapacity{
		CpuMillicoresTotal: 8000, CpuMillicoresRequested: 2500,
		MemoryBytesTotal: 16 << 30, MemoryBytesRequested: 5 << 30,
		PodsTotal: 220, PodsRunning: 30, PodsAssigned: 35, Platforms: []string{testPlatform},
	}
	f.agentServer().recordCurrentHeartbeat(t.Context(), f.clusterID, heartbeat)
	reportCapabilities(t, f.agentServer(), f.clusterID, heartbeat)
	sample := capacityOf(t, f)
	if sample == nil || sample.GetStale() || sample.GetCpuMillicoresRequested() != 2500 ||
		sample.GetMemoryBytesRequested() != 5<<30 ||
		sample.GetPodsAssigned() != 35 {
		t.Fatalf("reported capacity = %v", sample)
	}
	if sample.GetCpuMillicoresAllocatable() != 8000 || sample.GetMemoryBytesAllocatable() != 16<<30 ||
		sample.GetPodsAllocatable() != 220 ||
		sample.GetPodsRunning() != 30 {
		t.Fatalf("incomplete capacity = %v", sample)
	}
	heartbeat.Capacity = nil
	f.agentServer().recordCurrentHeartbeat(t.Context(), f.clusterID, heartbeat)
	reportCapabilities(t, f.agentServer(), f.clusterID, heartbeat)
	if got := capacityOf(t, f); !proto.Equal(got, sample) {
		t.Fatalf("missing sample replaced previous capacity: %v -> %v", sample, got)
	}
	var platforms []string
	if err := f.pool.QueryRow(t.Context(), "SELECT platforms FROM clusters WHERE id = $1", f.clusterID).
		Scan(&platforms); err != nil {
		t.Fatal(err)
	}
	if len(platforms) != 1 || platforms[0] != testPlatform {
		t.Fatalf("missing capacity cleared platforms: %v", platforms)
	}

	if _, err := f.pool.Exec(
		t.Context(),
		`UPDATE cluster_heartbeats SET capacity_reported_at = now() - interval '1 day' WHERE cluster_id = $1`,
		f.clusterID,
	); err != nil {
		t.Fatal(err)
	}
	f.agentServer().recordCurrentHeartbeat(t.Context(), f.clusterID, heartbeat)
	reportCapabilities(t, f.agentServer(), f.clusterID, heartbeat)
	if got := capacityOf(
		t,
		f,
	); !got.GetStale() ||
		got.GetCpuMillicoresRequested() != sample.GetCpuMillicoresRequested() {
		t.Fatalf("old sample refreshed by healthy heartbeat: %v", got)
	}
	heartbeat.Capacity = &agentv1.AgentCapacity{}
	f.agentServer().recordCurrentHeartbeat(t.Context(), f.clusterID, heartbeat)
	reportCapabilities(t, f.agentServer(), f.clusterID, heartbeat)
	if got := capacityOf(t, f); got == nil || got.GetStale() || got.GetCpuMillicoresRequested() != 0 {
		t.Fatalf("valid zero sample = %v", got)
	}
	if err := f.pool.QueryRow(t.Context(), "SELECT platforms FROM clusters WHERE id = $1", f.clusterID).
		Scan(&platforms); err != nil {
		t.Fatal(err)
	}
	if len(platforms) != 0 {
		t.Fatalf("explicit empty capacity retained old platforms: %v", platforms)
	}
}

func TestTheLatestReportReplacesTheStoredNodeRoom(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	stored := func() []capacity.Node {
		t.Helper()
		var data []byte
		if err := f.pool.QueryRow(
			t.Context(),
			"SELECT capacity_nodes FROM cluster_heartbeats WHERE cluster_id = $1",
			f.clusterID,
		).Scan(&data); err != nil {
			t.Fatal(err)
		}
		var nodes []capacity.Node
		if err := json.Unmarshal(data, &nodes); err != nil {
			t.Fatal(err)
		}
		return nodes
	}
	heartbeat := healthyHeartbeat()
	ready := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	heartbeat.Capacity.Nodes = []*agentv1.NodeRoom{
		{Name: "a", Platform: testPlatform, CpuMillicoresFree: 1500, MemoryBytesFree: 2 << 30, PodsFree: 100,
			ReadySince: timestamppb.New(ready)},
		{Name: "b", Platform: testPlatform, CpuMillicoresFree: 500, MemoryBytesFree: 1 << 30, PodsFree: 3,
			ReadySince: timestamppb.New(ready)},
	}
	f.agentServer().recordCurrentHeartbeat(t.Context(), f.clusterID, heartbeat)
	first := []capacity.Node{
		{Name: "a", Platform: testPlatform, CPU: 1500, Memory: 2 << 30, Pods: 100, ReadySince: ready},
		{Name: "b", Platform: testPlatform, CPU: 500, Memory: 1 << 30, Pods: 3, ReadySince: ready},
	}
	if got := stored(); !slices.Equal(got, first) {
		t.Fatalf("stored node room = %v, want %v", got, first)
	}

	heartbeat.Capacity.Nodes = heartbeat.GetCapacity().GetNodes()[1:]
	f.agentServer().recordCurrentHeartbeat(t.Context(), f.clusterID, heartbeat)
	if got := stored(); !slices.Equal(got, first[1:]) {
		t.Fatalf("node room after a node left = %v, want %v", got, first[1:])
	}

	heartbeat.Capacity = nil
	f.agentServer().recordCurrentHeartbeat(t.Context(), f.clusterID, heartbeat)
	if got := stored(); !slices.Equal(got, first[1:]) {
		t.Fatalf("a heartbeat without a report replaced the node room: %v", got)
	}
}

func TestClusterOperationsShowsDeployingSchedulingProblems(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	deployment := f.deployAs(t, genDb.DeploymentActorTypeUser, f.userID)
	detail := "0/2 nodes are available: 2 Insufficient memory"
	f.reportStatus(
		t,
		&agentv1.PlacementStatus{
			Problem: &agentv1.ProblemReport{Reason: string(loco.ProblemUnschedulable), Detail: detail},
		},
	)
	if status := f.placementStatus(t, deployment); status != genDb.PlacementStatusDeploying {
		t.Fatalf("test needs deploying placement, got %s", status)
	}
	server := operationsServer(f)
	request := &clusterv1.GetClusterOperationsRequest{ClusterId: f.clusterID.String()}
	response, err := server.GetClusterOperations(systemAdminContext(t), request)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.GetWorkloads()) != 1 {
		t.Fatalf("attention = %v", response.GetWorkloads())
	}
	work := response.GetWorkloads()[0]
	if work.GetId() != deployment.String() || work.GetResourceId() != f.resourceID.String() ||
		work.GetWorkspaceId() == "" ||
		work.GetOrgId() != f.tenant.orgID.String() ||
		work.GetEnvironmentId() != f.envID.String() ||
		work.GetDetail() != detail {
		t.Fatalf("work lacks link or scheduler reason: %v", work)
	}
	other, err := server.GetClusterOperations(
		systemAdminContext(t),
		&clusterv1.GetClusterOperationsRequest{ClusterId: f.otherCluster.String()},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(other.GetWorkloads()) != 0 {
		t.Fatalf("other cluster leaked work: %v", other)
	}
	f.reportStatus(t, &agentv1.PlacementStatus{Available: true, Healthy: true, Deployed: true})
	response, err = server.GetClusterOperations(systemAdminContext(t), request)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.GetWorkloads()) != 0 {
		t.Fatalf("recovered work still needs attention: %v", response.GetWorkloads())
	}
}

func TestClusterOperationsAuthorizesBeforeReadingAndHandlesMissingClusters(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	server := operationsServer(f)
	request := &clusterv1.GetClusterOperationsRequest{ClusterId: f.clusterID.String()}
	if _, err := server.GetClusterOperations(
		f.tenant.owner(t),
		request,
	); connect.CodeOf(
		err,
	) != connect.CodePermissionDenied {
		t.Fatalf("org owner read operations: %v", err)
	}
	reader := secretAuthzContext(t, genDb.EntityScope{EntityType: genDb.EntityTypeSystem, Scope: genDb.ScopeRead})
	if _, err := server.GetClusterOperations(reader, request); err != nil {
		t.Fatalf("system reader: %v", err)
	}
	if _, err := server.GetClusterOperations(
		reader,
		&clusterv1.GetClusterOperationsRequest{ClusterId: uuid.NewString()},
	); connect.CodeOf(
		err,
	) != connect.CodeNotFound {
		t.Fatalf("unknown cluster: %v", err)
	}
}

func TestClusterOperationsBuildAttention(t *testing.T) {
	t.Parallel()
	statuses := []genDb.BuildStatus{genDb.BuildStatusQueued, genDb.BuildStatusRunning, genDb.BuildStatusFailed}
	for _, status := range statuses {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()
			f := newDeployFixture(t)
			id := uuid.New()
			if _, err := f.pool.Exec(
				t.Context(),
				`INSERT INTO builds (platform, id, resource_id, cluster_id, status, source_type,
 source_key, source_size, dockerfile_path, image_repository, requested_by_audit_id, message)
VALUES ('linux/amd64', $1, $2, $3, $6, 'upload', $4, 10, 'Dockerfile', 'registry.loco.test/x', $5, $7)`,
				id,
				f.resourceID,
				f.clusterID,
				id.String(),
				f.requestedBy,
				status,
				status,
			); err != nil {
				t.Fatal(err)
			}
			server := operationsServer(f)
			response, err := server.GetClusterOperations(
				systemAdminContext(t), &clusterv1.GetClusterOperationsRequest{ClusterId: f.clusterID.String()},
			)
			if err != nil {
				t.Fatal(err)
			}
			if status == genDb.BuildStatusFailed {
				if len(response.GetWorkloads()) != 1 || response.GetWorkloads()[0].GetEnvironmentId() != "" ||
					response.GetWorkloads()[0].GetId() != id.String() {
					t.Fatalf("failed build without environment: %v", response.GetWorkloads())
				}
			} else if len(response.GetWorkloads()) != 0 {
				t.Fatalf("normal %s build needs attention: %v", status, response.GetWorkloads())
			}
		})
	}
}

func TestClusterOperationsShowsUnservedApplicationDomains(t *testing.T) {
	t.Parallel()
	f := newResourceStatusFixture(t)
	f.setClusterDomains(t, f.clusterID, testAppDomain)
	if _, err := f.pool.Exec(t.Context(), `INSERT INTO resource_domains
(resource_id, environment_id, domain, domain_source, subdomain_label, app_domain)
VALUES ($1, $2, $3, 'app', 'app', $4)`, f.resourceID, f.envID, domainsServedHostname, testAppDomain); err != nil {
		t.Fatal(err)
	}
	f.deployProduction(t, 1)
	f.ready(t, f.clusterID, 1)
	server := operationsServer(f.deployFixture)
	req := &clusterv1.GetClusterOperationsRequest{ClusterId: f.clusterID.String()}
	before, err := server.GetClusterOperations(systemAdminContext(t), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(before.GetWorkloads()) != 0 {
		t.Fatalf("healthy routed deployment needs attention: %v", before.GetWorkloads())
	}
	reportCapabilities(
		t,
		f.agentServer(),
		f.clusterID,
		&agentv1.Heartbeat{Role: clusterv1.ClusterRole_CLUSTER_ROLE_ALL},
	)
	if status := f.placementStatus(t, f.liveDeployment(t)); status != genDb.PlacementStatusRunning {
		t.Fatalf("test needs a running placement, got %s", status)
	}
	after, err := server.GetClusterOperations(systemAdminContext(t), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.GetWorkloads()) != 1 {
		t.Fatalf("unserved hostname missing from attention: %v", after.GetWorkloads())
	}
	work := after.GetWorkloads()[0]
	if work.GetStatus() != string(genDb.PlacementStatusDegraded) || work.GetMessage() != "" ||
		!slices.Equal(work.GetUnservedDomains(), []string{domainsServedHostname}) {
		t.Fatalf("unserved hostname explanation = %v", work)
	}
	reportCapabilities(t, f.agentServer(), f.clusterID, &agentv1.Heartbeat{
		Role: clusterv1.ClusterRole_CLUSTER_ROLE_ALL, Domains: []string{testAppDomain},
	})
	recovered, err := server.GetClusterOperations(systemAdminContext(t), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(recovered.GetWorkloads()) != 0 {
		t.Fatalf("restored hostname still needs attention: %v", recovered.GetWorkloads())
	}
}

package service

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/capacitymetrics"
	ch "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/systemtenant"
)

const reservationNode = "allocation-node"

const reservationSampleInterval = "60s"

func TestCapacityTelemetryPagesRankedConsumersAndPinsTheirCollection(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newTestClickHouse(t)
	cfg := testAgentConfig()
	server := NewClusterAdminServer(
		f.pool,
		f.queries,
		cfg.JoinTokenTTL,
		cfg.JoinTokenMaxTTL,
		testHeartbeatInterval,
		client,
	)
	ctx := systemAdminContext(t)
	at := time.Now().UTC().Truncate(time.Millisecond).Add(-2 * time.Minute)
	workspaces := make([]uuid.UUID, 31)
	pods := make([]reservationPod, 0, 43)
	for i := range workspaces {
		workspaces[i] = f.tenant.workspace(t, fmt.Sprintf("allocation-%02d", i))
		pods = append(
			pods,
			reservationPod{
				node:      reservationNode,
				workspace: workspaces[i].String(),
				namespace: fmt.Sprintf("env-%02d", i),
				resource:  uuid.NewString(),
				cpu:       int64(i + 1),
				memory:    int64(31-i) * mebibyte,
			},
		)
	}
	pods = append(
		pods,
		reservationPod{node: reservationNode, namespace: kubeSystemNamespace, cpu: 100, memory: 200 * mebibyte},
	)
	for i := range 11 {
		pods = append(pods, reservationPod{node: fmt.Sprintf("system-node-%02d", i), cpu: 1, memory: mebibyte})
	}
	publishReservationPods(t, client, f.clusterID, at, pods)
	// Uppercase UUIDs name the same cluster and workspace.
	cluster := strings.ToUpper(f.clusterID.String())
	listed, err := server.ListClusterNodes(ctx, &clusterv1.ListClusterNodesRequest{ClusterId: cluster})
	if err != nil {
		t.Fatal(err)
	}
	if listed.GetTotalCount() != 12 || len(listed.GetNodes()) != 10 {
		t.Fatalf("node list page: %v", listed)
	}
	busiest := listed.GetNodes()[0]
	if busiest.GetName() != reservationNode || busiest.GetCpuMillicoresRequested() != 596 {
		t.Fatalf("node list ranking/requests: %v", listed)
	}
	checkNodePages(t, server, f.clusterID.String())
	req := &clusterv1.GetNodeAllocationsRequest{
		ClusterId: cluster,
		Node:      reservationNode,
		SampleId:  listed.GetSample().GetId(),
	}
	checkNodeConsumerMembership(t, server, req, workspaces)

	// These rows must be ranked across the organization before the 25-row page is cut.
	for _, memorySort := range []bool{false, true} {
		rows, readErr := server.ListWorkspaceAllocations(
			ctx,
			&clusterv1.ListWorkspaceAllocationsRequest{
				OrgId:  f.tenant.orgID.String(),
				Query:  "allocation-",
				Page:   1,
				Memory: memorySort,
			},
		)
		if readErr != nil {
			t.Fatal(readErr)
		}
		expected := workspaces[5]
		if memorySort {
			expected = workspaces[25]
		}
		workspacePageBounded := rows.GetTotalCount() == 31 && len(rows.GetWorkspaces()) == 6
		if !workspacePageBounded || rows.GetWorkspaces()[0].GetWorkspaceId() != expected.String() {
			t.Fatalf("global ranking memory=%v: %v", memorySort, rows)
		}
	}
	publishReservationPods(
		t,
		client,
		f.clusterID,
		at.Add(time.Minute),
		[]reservationPod{
			{
				node:      reservationNode,
				workspace: workspaces[30].String(),
				resource:  uuid.NewString(),
				cpu:       2000,
				memory:    mebibyte,
			},
		},
	)
	newest, err := server.ListClusterNodes(ctx, &clusterv1.ListClusterNodesRequest{ClusterId: f.clusterID.String()})
	if err != nil {
		t.Fatal(err)
	}
	if newest.GetSample().GetId() == listed.GetSample().GetId() {
		t.Fatalf("new collection not published: %v", newest)
	}
	if newest.GetTotalCount() != 1 || newest.GetNodes()[0].GetCpuMillicoresRequested() != 2000 {
		t.Fatalf("new collection not published: %v", newest)
	}
	req.Memory = false
	req.Query = ""
	req.RemainderOnly = false
	pinned, err := server.GetNodeAllocations(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	sampleRetained := pinned.GetSample().GetId() == listed.GetSample().GetId() &&
		pinned.GetNode().GetCpuMillicoresRequested() == 596
	if !sampleRetained || pinned.GetRemainder().GetCpuMillicores() != 210 {
		t.Fatalf("t2 publication replaced t1 inspector: %v", pinned)
	}
	_, err = server.ListClusterNodes(
		f.tenant.owner(t),
		&clusterv1.ListClusterNodesRequest{ClusterId: f.clusterID.String()},
	)
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("tenant node read = %v", err)
	}
}

const kubeSystemNamespace = "kube-system"

// busiestNamespace holds the workspace with the most CPU in the consumer test.
const busiestNamespace = "env-30"

func checkNodeConsumerMembership(
	t *testing.T,
	server *ClusterAdminServer,
	req *clusterv1.GetNodeAllocationsRequest,
	workspaces []uuid.UUID,
) {
	t.Helper()
	detail, err := server.GetNodeAllocations(systemAdminContext(t), req)
	if err != nil {
		t.Fatal(err)
	}
	consumersBounded := len(detail.GetTop()) == 12 && len(detail.GetConsumers()) == 10
	if !consumersBounded || detail.GetTotalCount() != 32 {
		t.Fatalf("bounded consumer reads: %v", detail)
	}
	// System pods and workspaces rank together as namespaces.
	top := detail.GetTop()
	system := [4]any{top[0].GetId(), top[0].GetName(), top[0].GetKind(), top[0].GetCpuMillicores()}
	if system != [4]any{kubeSystemNamespace, kubeSystemNamespace, "namespace", int64(100)} {
		t.Fatalf("system namespace: %v", top[0])
	}
	owned := [3]string{top[1].GetId(), top[1].GetWorkspaceId(), top[1].GetWorkspaceName()}
	ownedWant := [3]string{busiestNamespace, workspaces[30].String(), "allocation-30"}
	namedNamespace := top[1].GetName() == busiestNamespace && top[1].GetKind() == "namespace"
	if owned != ownedWant || !namedNamespace {
		t.Fatalf("workspace namespace: %v", top[1])
	}
	if detail.GetRemainder().GetCpuMillicores() != 210 {
		t.Fatalf("remainder: %v", detail)
	}
	req.RemainderOnly = true
	req.Page = 1
	rest, err := server.GetNodeAllocations(systemAdminContext(t), req)
	if err != nil {
		t.Fatal(err)
	}
	remainderPageBounded := rest.GetTotalCount() == 20 && len(rest.GetConsumers()) == 10
	if !remainderPageBounded || rest.GetConsumers()[0].GetWorkspaceId() != workspaces[9].String() {
		t.Fatalf("exact Other page: %v", rest)
	}
	req.Page = 0
	req.Query = "ENV-30"
	excluded, err := server.GetNodeAllocations(systemAdminContext(t), req)
	if err != nil {
		t.Fatal(err)
	}
	if excluded.GetTotalCount() != 0 || len(excluded.GetConsumers()) != 0 {
		t.Fatalf("CPU top member leaked into Other: %v", excluded)
	}
	req.Memory = true
	memory, err := server.GetNodeAllocations(systemAdminContext(t), req)
	if err != nil {
		t.Fatal(err)
	}
	memoryMemberCorrect := memory.GetTotalCount() == 1 && memory.GetConsumers()[0].GetId() == busiestNamespace
	if !memoryMemberCorrect || memory.GetRemainder().GetMemoryBytes() != 210*mebibyte {
		t.Fatalf("memory Other membership/search: %v", memory)
	}
	scoped := &clusterv1.GetNodeAllocationsRequest{
		ClusterId:   req.GetClusterId(),
		Node:        req.GetNode(),
		SampleId:    req.GetSampleId(),
		WorkspaceId: strings.ToUpper(workspaces[30].String()),
	}
	workspace, err := server.GetNodeAllocations(systemAdminContext(t), scoped)
	if err != nil {
		t.Fatal(err)
	}
	if workspace.GetTotalCount() != 1 || workspace.GetWorkspaceId() != workspaces[30].String() {
		t.Fatalf("workspace-scoped node read: %v", workspace)
	}
}

func TestCapacityTelemetryResourceReadsPreserveEnvironmentAndResourceGrants(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newTestClickHouse(t)
	var workspace uuid.UUID
	if err := f.pool.QueryRow(t.Context(), "SELECT workspace_id FROM resources WHERE id=$1", f.resourceID).
		Scan(&workspace); err != nil {
		t.Fatal(err)
	}
	staging := f.tenant.environment(t, workspace, "capacity-staging")
	sibling := f.tenant.resource(t, workspace, "capacity-sibling", &resourcev1.ServiceSpec{})
	at := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Minute)
	publishReservationPods(t, client, f.clusterID, at, []reservationPod{
		{
			node:        reservationNode,
			workspace:   workspace.String(),
			resource:    f.resourceID.String(),
			environment: f.envID.String(),
			cpu:         200,
			memory:      128 * mebibyte,
		},
		{
			node:        reservationNode,
			workspace:   workspace.String(),
			resource:    f.resourceID.String(),
			environment: staging.String(),
			cpu:         700,
			memory:      256 * mebibyte,
		},
		{
			node:      reservationNode,
			workspace: workspace.String(),
			resource:  f.resourceID.String(),
			build:     uuid.NewString(),
			cpu:       300,
			memory:    64 * mebibyte,
		},
		{
			node:        reservationNode,
			workspace:   workspace.String(),
			resource:    sibling.String(),
			environment: f.envID.String(),
			cpu:         900,
			memory:      512 * mebibyte,
		},
	})
	server := NewResourceServer(
		f.pool,
		f.queries,
		testServiceDefaults(),
		testClusterSilentAfter,
		limits.Defaults(),
		client,
		nil,
		nil,
		nil,
	)
	ctx := reqctx.WithPrincipal(
		t.Context(),
		reqctx.Principal{
			Scopes: []genDb.EntityScope{
				{EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeRead},
			},
		},
	)
	for _, scope := range []struct {
		environment uuid.UUID
		cpu, memory int64
	}{{f.envID, 200, 128 * mebibyte}, {staging, 700, 256 * mebibyte}} {
		reply, err := server.ListResourceAllocations(
			ctx,
			&resourcev1.ListResourceAllocationsRequest{
				WorkspaceId: workspace.String(),
				// An uppercase UUID names the same environment.
				EnvironmentId: strings.ToUpper(scope.environment.String()),
				PageSize:      100,
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		if reply.GetTotalCount() != 1 || len(reply.GetResources()) != 1 {
			t.Fatalf("resource grant leaked sibling: %v", reply)
		}
		row := reply.GetResources()[0]
		runtimeCorrect := row.GetCpuMillicores() == scope.cpu && row.GetMemoryBytes() == scope.memory
		if row.GetResourceId() != f.resourceID.String() || !runtimeCorrect {
			t.Fatalf("runtime environment %s: %v", scope.environment, reply)
		}
		if reply.GetWorkspaceBuildCpuMillicores() != 300 || reply.GetWorkspaceBuildMemoryBytes() != 64*mebibyte {
			t.Fatalf("workspace build was filtered/assigned to runtime: %v", reply)
		}
		if reply.GetWorkspaceId() != workspace.String() || reply.GetEnvironmentId() != scope.environment.String() {
			t.Fatalf("response scope: %v", reply)
		}
	}
	filtered, err := server.ListResourceAllocations(
		ctx,
		&resourcev1.ListResourceAllocationsRequest{
			WorkspaceId: workspace.String(),
			ResourceIds: []string{sibling.String()},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if filtered.GetTotalCount() != 0 || len(filtered.GetResources()) != 0 {
		t.Fatalf("explicit unauthorized resource leaked: %v", filtered)
	}
	foreign := f.tenant.workspace(t, "capacity-foreign")
	_, err = server.ListResourceAllocations(
		ctx,
		&resourcev1.ListResourceAllocationsRequest{
			WorkspaceId:   workspace.String(),
			EnvironmentId: f.tenant.defaultEnvironment(t, foreign).String(),
		},
	)
	if !errors.Is(err, ErrEnvironmentNotFound) {
		t.Fatalf("foreign environment = %v", err)
	}
}

const (
	rankedA  = "rank-a"
	rankedB  = "rank-b"
	rankedC  = "rank-c"
	unranked = "unranked"
)

func TestResourceAllocationsSearchRankAndPageInTheQuery(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newTestClickHouse(t)
	workspace := f.tenant.workspace(t, "capacity-ranking")
	environment := f.tenant.defaultEnvironment(t, workspace)
	ids := map[string]uuid.UUID{}
	for _, name := range []string{rankedA, rankedB, rankedC, unranked} {
		ids[name] = f.tenant.resource(t, workspace, name, &resourcev1.ServiceSpec{})
	}
	pods := make([]reservationPod, 0, 5)
	for name, memory := range map[string]int64{rankedA: 300, rankedB: 100, unranked: 999} {
		pods = append(pods, reservationPod{
			node:        reservationNode,
			workspace:   workspace.String(),
			resource:    ids[name].String(),
			environment: environment.String(),
			cpu:         1,
			memory:      memory * mebibyte,
		})
	}
	// Builds of a resource off the page and of one outside the search still count for the workspace.
	for _, name := range []string{rankedC, unranked} {
		pods = append(pods, reservationPod{
			node:      reservationNode,
			workspace: workspace.String(),
			resource:  ids[name].String(),
			build:     uuid.NewString(),
			cpu:       250,
			memory:    mebibyte,
		})
	}
	publishReservationPods(t, client, f.clusterID, time.Now().UTC().Truncate(time.Millisecond).Add(-time.Minute), pods)
	server := NewResourceServer(
		f.pool,
		f.queries,
		testServiceDefaults(),
		testClusterSilentAfter,
		limits.Defaults(),
		client,
		nil,
		nil,
		nil,
	)
	for _, tc := range []struct {
		ascending bool
		page      int32
		want      []string
	}{
		{page: 0, want: []string{rankedA, rankedB}},
		{page: 1, want: []string{rankedC}},
		{ascending: true, page: 0, want: []string{rankedC, rankedB}},
	} {
		reply, err := server.ListResourceAllocations(
			f.tenant.owner(t),
			&resourcev1.ListResourceAllocationsRequest{
				WorkspaceId:   workspace.String(),
				EnvironmentId: environment.String(),
				Query:         "RANK-",
				Memory:        true,
				Ascending:     tc.ascending,
				Page:          tc.page,
				PageSize:      2,
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, row := range reply.GetResources() {
			got = append(got, row.GetName())
		}
		if reply.GetTotalCount() != 3 || !slices.Equal(got, tc.want) {
			t.Fatalf("ascending=%v page=%d: total=%d rows=%v", tc.ascending, tc.page, reply.GetTotalCount(), got)
		}
		if reply.GetWorkspaceBuildCpuMillicores() != 500 || reply.GetWorkspaceBuildMemoryBytes() != 2*mebibyte {
			t.Fatalf("workspace builds follow the page or search: %v", reply)
		}
	}
	// The nil ID names no resource, leaving the workspace build total alone.
	none, err := server.ListResourceAllocations(
		f.tenant.owner(t),
		&resourcev1.ListResourceAllocationsRequest{
			WorkspaceId:   workspace.String(),
			EnvironmentId: environment.String(),
			ResourceIds:   []string{uuid.Nil.String()},
			PageSize:      1,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if none.GetTotalCount() != 0 || len(none.GetResources()) != 0 {
		t.Fatalf("the nil ID named a resource: %v", none)
	}
	if none.GetWorkspaceBuildCpuMillicores() != 500 || none.GetWorkspaceBuildMemoryBytes() != 2*mebibyte {
		t.Fatalf("workspace builds without a resource: %v", none)
	}
}

// checkNodePages pages and searches the 12 nodes the ranking test publishes.
func checkNodePages(t *testing.T, server *ClusterAdminServer, cluster string) {
	t.Helper()
	ctx := systemAdminContext(t)
	for _, tc := range []struct {
		page  int32
		query string
		nodes int
		total int32
	}{
		{page: 1, nodes: 2, total: 12},
		{page: 5, nodes: 0, total: 12},
		{query: "system-node-10", nodes: 1, total: 1},
	} {
		reply, err := server.ListClusterNodes(
			ctx,
			&clusterv1.ListClusterNodesRequest{ClusterId: cluster, Page: tc.page, Query: tc.query},
		)
		if err != nil {
			t.Fatal(err)
		}
		if len(reply.GetNodes()) != tc.nodes || reply.GetTotalCount() != tc.total {
			t.Fatalf("page=%d query=%q: %v", tc.page, tc.query, reply)
		}
	}
}

type reservationPod struct {
	node, workspace, resource, environment, build, namespace string
	cpu, memory                                              int64
}

// Synthetic points enter real ClickHouse storage; these tests exercise service scope,
// ranking and database enrichment rather than the collector's Kubernetes accounting.
func publishReservationPods(t *testing.T, client *ch.Client, cluster uuid.UUID, at time.Time, pods []reservationPod) {
	t.Helper()
	attrs := map[string]string{
		workspaceAttribute:       systemtenant.WorkspaceID,
		retentionAttribute:       "1",
		"loco.cluster.id":        cluster.String(),
		capacitymetrics.Interval: reservationSampleInterval,
	}
	batch, err := client.Conn().
		PrepareBatch(t.Context(), "INSERT INTO otel_metrics_gauge (ResourceAttributes,MetricName,Attributes,TimeUnix,Value)")
	if err != nil {
		t.Fatal(err)
	}
	const source = "capacity-service-test"
	for i, pod := range pods {
		labels := map[string]string{
			capacitymetrics.Source:      source,
			capacitymetrics.PodUID:      fmt.Sprintf("pod-%d", i),
			capacitymetrics.Pod:         fmt.Sprintf("pod-%d", i),
			capacitymetrics.Node:        pod.node,
			capacitymetrics.Workspace:   pod.workspace,
			capacitymetrics.Resource:    pod.resource,
			capacitymetrics.Environment: pod.environment,
			capacitymetrics.Build:       pod.build,
			capacitymetrics.Namespace:   pod.namespace,
		}
		if err = batch.Append(attrs, capacitymetrics.CPU, labels, at, float64(pod.cpu)/1000); err != nil {
			t.Fatal(err)
		}
		if err = batch.Append(attrs, capacitymetrics.Memory, labels, at, float64(pod.memory)); err != nil {
			t.Fatal(err)
		}
	}
	if err = batch.Append(
		attrs,
		capacitymetrics.Pods,
		map[string]string{capacitymetrics.Source: source},
		at,
		float64(len(pods)),
	); err != nil {
		t.Fatal(err)
	}
	if err = batch.Send(); err != nil {
		t.Fatal(err)
	}
}

const controlPlaneNode = "cp-node"

func TestControlPlaneNodesListFromTheirNativeCapacity(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newTestClickHouse(t)
	cfg := testAgentConfig()
	server := NewClusterAdminServer(
		f.pool, f.queries, cfg.JoinTokenTTL, cfg.JoinTokenMaxTTL, testHeartbeatInterval, client,
	)
	at := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Minute)
	batch, err := client.Conn().PrepareBatch(t.Context(),
		"INSERT INTO otel_metrics_gauge (ResourceAttributes, MetricName, TimeUnix, Value)")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		cluster, node, metric string
		value                 float64
	}{
		{systemtenant.ControlPlaneClusterID, controlPlaneNode, "k8s.node.allocatable_cpu", 4},
		{systemtenant.ControlPlaneClusterID, controlPlaneNode, "k8s.node.condition_ready", 1},
		{f.clusterID.String(), "worker-node", "k8s.node.condition_ready", 1},
	} {
		attrs := map[string]string{
			workspaceAttribute:       systemtenant.WorkspaceID,
			retentionAttribute:       "1",
			syncClusterIDAttr:        row.cluster,
			nodeAttribute:            row.node,
			capacitymetrics.Interval: reservationSampleInterval,
		}
		if err = batch.Append(attrs, row.metric, at, row.value); err != nil {
			t.Fatal(err)
		}
	}
	if err = batch.Send(); err != nil {
		t.Fatal(err)
	}

	listed, err := server.ListClusterNodes(
		systemAdminContext(t),
		&clusterv1.ListClusterNodesRequest{ClusterId: systemtenant.ControlPlaneClusterID},
	)
	if err != nil {
		t.Fatal(err)
	}
	nodes := listed.GetNodes()
	if len(nodes) != 1 || nodes[0].GetName() != controlPlaneNode || !nodes[0].GetReady() ||
		nodes[0].GetCpuMillicoresAllocatable() != 4000 || listed.GetSample() != nil {
		t.Fatalf("control-plane nodes = %v, want cp-node ready with 4 CPUs and no reservation sample", listed)
	}
}

func TestCapacityTelemetryClusterNamespacesAndPods(t *testing.T) {
	t.Parallel()
	const nodeA, nodeB = "node-a", "node-b"
	const systemNamespace = "loco-system"
	const secondPod = "pod-1"
	const podKind = "pod"
	f := newDeployFixture(t)
	client := newTestClickHouse(t)
	cfg := testAgentConfig()
	server := NewClusterAdminServer(
		f.pool,
		f.queries,
		cfg.JoinTokenTTL,
		cfg.JoinTokenMaxTTL,
		testHeartbeatInterval,
		client,
	)
	at := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Minute)
	publishReservationPods(t, client, f.clusterID, at, []reservationPod{
		{node: nodeA, namespace: systemNamespace, cpu: 100, memory: 10},
		{node: nodeB, namespace: systemNamespace, cpu: 200, memory: 20},
		{node: nodeB, namespace: "loco-obs", cpu: 50, memory: 30},
	})
	ctx := systemAdminContext(t)
	nodes, err := server.ListClusterNodes(ctx, &clusterv1.ListClusterNodesRequest{ClusterId: f.clusterID.String()})
	if err != nil {
		t.Fatal(err)
	}
	req := &clusterv1.GetNodeAllocationsRequest{ClusterId: f.clusterID.String(), SampleId: nodes.GetSample().GetId()}
	cluster, err := server.GetNodeAllocations(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if cluster.GetTotalCount() != 2 || cluster.GetConsumers()[0].GetName() != systemNamespace ||
		cluster.GetConsumers()[0].GetCpuMillicores() != 300 {
		t.Fatalf("cluster namespaces=%v", cluster)
	}
	req.Namespace = systemNamespace
	req.Sort = sortByName
	req.Ascending = true
	pods, err := server.GetNodeAllocations(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if pods.GetTotalCount() != 2 || pods.GetConsumers()[0].GetName() != "pod-0" ||
		pods.GetConsumers()[1].GetName() != secondPod {
		t.Fatalf("namespace pods=%v", pods)
	}
	if pods.GetConsumers()[0].GetKind() != podKind {
		t.Fatalf("pod consumer=%v", pods.GetConsumers()[0])
	}
	req.Query = secondPod
	filtered, err := server.GetNodeAllocations(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if filtered.GetTotalCount() != 1 || filtered.GetConsumers()[0].GetCpuMillicores() != 200 {
		t.Fatalf("pod search=%v", filtered)
	}
	req.Query = ""
	req.Node = nodeA
	node, err := server.GetNodeAllocations(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if node.GetTotalCount() != 1 || node.GetConsumers()[0].GetName() != "pod-0" {
		t.Fatalf("node scope=%v", node)
	}
}

func TestCapacityTelemetrySortsResourceNamesBeforePaging(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newTestClickHouse(t)
	workspace := f.tenant.workspace(t, "sort-reservations")
	pods := make([]reservationPod, 0, 12)
	ids := make([]uuid.UUID, 0, 12)
	for i := range 12 {
		resource := f.tenant.resource(t, workspace, fmt.Sprintf("sort-seed-%02d", i), &resourcev1.ServiceSpec{})
		ids = append(ids, resource)
		pods = append(pods, reservationPod{node: reservationNode, workspace: workspace.String(),
			resource: resource.String(), namespace: "sort-reservations", cpu: int64(i + 1)})
	}
	// Oppose display-name order to ID order so UUID sorting cannot accidentally pass.
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	for i, id := range ids {
		if _, err := f.pool.Exec(t.Context(), "UPDATE resources SET name=$2 WHERE id=$1",
			id, fmt.Sprintf("Alpha-%02d", len(ids)-1-i)); err != nil {
			t.Fatal(err)
		}
	}
	pods = append(
		pods,
		reservationPod{node: reservationNode, workspace: workspace.String(), namespace: "sort-reservations", cpu: 20},
	)
	publishReservationPods(t, client, f.clusterID, time.Now().UTC().Truncate(time.Millisecond).Add(-time.Minute), pods)
	cfg := testAgentConfig()
	server := NewClusterAdminServer(f.pool, f.queries, cfg.JoinTokenTTL, cfg.JoinTokenMaxTTL,
		testHeartbeatInterval, client)
	ctx := systemAdminContext(t)
	nodes, err := server.ListClusterNodes(ctx, &clusterv1.ListClusterNodesRequest{ClusterId: f.clusterID.String()})
	if err != nil {
		t.Fatal(err)
	}
	for _, ascending := range []bool{true, false} {
		var names []string
		for page := range 2 {
			response, readErr := server.GetNodeAllocations(ctx, &clusterv1.GetNodeAllocationsRequest{
				ClusterId: f.clusterID.String(), SampleId: nodes.GetSample().GetId(), WorkspaceId: workspace.String(),
				Sort: sortByName, Ascending: ascending, Page: int32(page),
			})
			if readErr != nil {
				t.Fatal(readErr)
			}
			for _, consumer := range response.GetConsumers() {
				names = append(names, consumer.GetName())
			}
		}
		expected := make([]string, 0, 13)
		for i := range 12 {
			expected = append(expected, fmt.Sprintf("Alpha-%02d", i))
		}
		expected = append(expected, noResourceName)
		if !ascending {
			slices.Reverse(expected)
		}
		if !slices.Equal(names, expected) {
			t.Fatalf("resource pages=%v, want %v", names, expected)
		}
	}

	response, err := server.GetNodeAllocations(ctx, &clusterv1.GetNodeAllocationsRequest{
		ClusterId: f.clusterID.String(), SampleId: nodes.GetSample().GetId(), WorkspaceId: workspace.String(),
		Query: noResourceName,
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.GetTotalCount() != 1 || len(response.GetConsumers()) != 1 ||
		response.GetConsumers()[0].GetName() != noResourceName {
		t.Fatalf("search No resource=%v", response)
	}
}

func TestCapacityTelemetryClusterNativeRequiresEveryReservedNode(t *testing.T) {
	const nativeA, nativeB = "native-a", "native-b"
	for _, tc := range []struct {
		name                  string
		second, memory, stale bool
		cpu, bytes            *int64
	}{
		{"complete", true, true, false, new(int64(6000)), new(int64(6 * 1024 * mebibyte))},
		{"missing node", false, false, false, nil, nil},
		{"missing memory", true, false, false, new(int64(6000)), nil},
		{"stale member", true, true, true, new(int64(6000)), new(int64(6 * 1024 * mebibyte))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newDeployFixture(t)
			client := newTestClickHouse(t)
			at := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Minute)
			publishReservationPods(t, client, f.clusterID, at, []reservationPod{
				{node: nativeA, namespace: "loco-system", cpu: 100, memory: mebibyte},
				{node: nativeB, namespace: "loco-obs", cpu: 200, memory: 2 * mebibyte},
			})
			batch, err := client.Conn().
				PrepareBatch(t.Context(), "INSERT INTO otel_metrics_gauge (ResourceAttributes,MetricName,TimeUnix,Value)")
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{nativeA, nativeB} {
				if name == nativeB && !tc.second {
					continue
				}
				stamp := at
				if name == nativeB && tc.stale {
					stamp = at.Add(-3 * time.Minute)
				}
				attrs := map[string]string{
					workspaceAttribute:       systemtenant.WorkspaceID,
					retentionAttribute:       "1",
					syncClusterIDAttr:        f.clusterID.String(),
					nodeAttribute:            name,
					capacitymetrics.Interval: reservationSampleInterval,
				}
				cpu, memory := float64(4), float64(4*1024*mebibyte)
				if name == nativeB {
					cpu, memory = 2, float64(2*1024*mebibyte)
				}
				if err = batch.Append(attrs, "k8s.node.allocatable_cpu", stamp, cpu); err != nil {
					t.Fatal(err)
				}
				if name == nativeA || tc.memory {
					if err = batch.Append(attrs, "k8s.node.allocatable_memory", stamp, memory); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err = batch.Send(); err != nil {
				t.Fatal(err)
			}
			cfg := testAgentConfig()
			server := NewClusterAdminServer(
				f.pool,
				f.queries,
				cfg.JoinTokenTTL,
				cfg.JoinTokenMaxTTL,
				testHeartbeatInterval,
				client,
			)
			nodes, err := server.ListClusterNodes(
				systemAdminContext(t),
				&clusterv1.ListClusterNodesRequest{ClusterId: f.clusterID.String()},
			)
			if err != nil {
				t.Fatal(err)
			}
			response, err := server.GetNodeAllocations(
				systemAdminContext(t),
				&clusterv1.GetNodeAllocationsRequest{
					ClusterId: f.clusterID.String(),
					SampleId:  nodes.GetSample().GetId(),
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			node := response.GetNode()
			if !reflect.DeepEqual(node.CpuMillicoresAllocatable, tc.cpu) ||
				!reflect.DeepEqual(node.MemoryBytesAllocatable, tc.bytes) {
				t.Fatalf("capacity=%v, want CPU %v memory %v", node, tc.cpu, tc.bytes)
			}
			incomplete := !tc.second || !tc.memory
			if want := tc.stale || incomplete; node.GetCapacityStale() != want {
				t.Fatalf("capacity stale=%v, want %v", node.GetCapacityStale(), want)
			}
			if node.GetCpuMillicoresRequested() != 300 {
				t.Fatalf("reserved CPU=%d, want both nodes' 300m", node.GetCpuMillicoresRequested())
			}
			t.Logf(
				"%s: allocatable CPU=%dm (known=%v), memory=%d bytes (known=%v), stale=%v; requests=%dm",
				tc.name,
				node.GetCpuMillicoresAllocatable(),
				node.CpuMillicoresAllocatable != nil,
				node.GetMemoryBytesAllocatable(),
				node.MemoryBytesAllocatable != nil,
				node.GetCapacityStale(),
				node.GetCpuMillicoresRequested(),
			)
		})
	}
}

func TestCapacityTelemetrySortsAndSearchesNamespacesByWorkspaceAndEnvironmentName(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newTestClickHouse(t)
	other := seedTenant(t, f.pool, f.queries, "second-owner@example.com", "second-org")
	// Two workspaces in different organizations share a name.
	first, second := f.tenant.workspace(t, "shop"), other.workspace(t, "shop")
	firstProduction, secondProduction := f.tenant.defaultEnvironment(t, first), other.defaultEnvironment(t, second)
	f.tenant.renameEnvironment(t, firstProduction, "production")
	other.renameEnvironment(t, secondProduction, "production")
	firstStaging := f.tenant.environment(t, first, "staging")
	publishReservationPods(t, client, f.clusterID, time.Now().UTC().Truncate(time.Millisecond).Add(-time.Minute),
		[]reservationPod{
			{
				node:        reservationNode,
				workspace:   first.String(),
				environment: firstProduction.String(),
				namespace:   "ns-a-prod",
				cpu:         10,
			},
			{
				node:        reservationNode,
				workspace:   first.String(),
				environment: firstStaging.String(),
				namespace:   "ns-a-stage",
				cpu:         20,
			},
			{
				node:        reservationNode,
				workspace:   second.String(),
				environment: secondProduction.String(),
				namespace:   "ns-b-prod",
				cpu:         30,
			},
			{node: reservationNode, workspace: "opaque-workspace", namespace: "ns-opaque", cpu: 40},
			{node: reservationNode, namespace: "loco-system", cpu: 50},
		})
	cfg := testAgentConfig()
	server := NewClusterAdminServer(
		f.pool,
		f.queries,
		cfg.JoinTokenTTL,
		cfg.JoinTokenMaxTTL,
		testHeartbeatInterval,
		client,
	)
	ctx := systemAdminContext(t)
	nodes, err := server.ListClusterNodes(ctx, &clusterv1.ListClusterNodesRequest{ClusterId: f.clusterID.String()})
	if err != nil {
		t.Fatal(err)
	}
	read := func(sort, query string) string {
		t.Helper()
		response, readErr := server.GetNodeAllocations(ctx, &clusterv1.GetNodeAllocationsRequest{
			ClusterId: f.clusterID.String(),
			SampleId:  nodes.GetSample().GetId(),
			Sort:      sort,
			Ascending: true,
			Query:     query,
		})
		if readErr != nil {
			t.Fatal(readErr)
		}
		labels := make([]string, 0, len(response.GetConsumers()))
		for _, consumer := range response.GetConsumers() {
			labels = append(
				labels,
				consumer.GetName()+"="+consumer.GetWorkspaceName()+"/"+consumer.GetEnvironmentName(),
			)
		}
		return strings.Join(labels, " ")
	}
	// A namespace without a workspace record, or with an unparseable workspace, sorts by its own name.
	// Workspaces named alike tie on environment name, then on namespace.
	want := "loco-system=/ ns-opaque=/ ns-a-prod=shop/production ns-b-prod=shop/production ns-a-stage=shop/staging"
	if got := read(sortByName, ""); got != want {
		t.Fatalf("sorted:\n got %s\nwant %s", got, want)
	}
	// Without a sort, the consumers follow their reservations and still carry their names.
	wantByReservation := "loco-system=/ ns-opaque=/ ns-b-prod=shop/production " +
		"ns-a-stage=shop/staging ns-a-prod=shop/production"
	if got := read("", ""); got != wantByReservation {
		t.Fatalf("by reservation:\n got %s\nwant %s", got, wantByReservation)
	}
	for query, want := range map[string]string{
		"production":  "ns-a-prod=shop/production ns-b-prod=shop/production",
		"shop / stag": "ns-a-stage=shop/staging",
		"ns-opaque":   "ns-opaque=/",
	} {
		if got := read(sortByName, query); got != want {
			t.Fatalf("search %q:\n got %s\nwant %s", query, got, want)
		}
	}
}

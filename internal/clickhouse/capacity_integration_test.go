package clickhouse

import (
	"fmt"
	"maps"
	"strconv"
	"testing"
	"time"

	chdriver "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"
	"github.com/team-loco/loco/internal/capacitymetrics"
	"github.com/team-loco/loco/internal/systemtenant"
)

const capacityTestInterval = "60s"
const capacityFleetRuntime = "fleet-runtime"
const capacityFleetEmpty = "fleet-empty"
const capacityFleetPartial = "fleet-partial"
const capacityFleetBuild = "fleet-build"

const capacityTestNodeA = "node-a"
const capacityTestNodeB = "node-b"
const nativeNodeAttribute = "k8s.node.name"
const capacityClusterAttribute = "loco.cluster.id"

func TestCapacityUsesCompleteCollectionsAndPreservesScope(t *testing.T) {
	t.Parallel()
	f := newQueryFixture(t)
	const cluster = "cluster-a"
	const source = "source-a"
	at := time.Now().UTC().Truncate(time.Millisecond).Add(-2 * time.Minute)
	insert := func(metric string, when time.Time, value float64, labels map[string]string) {
		t.Helper()
		attrs := map[string]string{
			workspaceAttributeKey:    systemtenant.WorkspaceID,
			retentionAttributeKey:    "1",
			capacityClusterAttribute: cluster,
			nativeNodeAttribute:      "exporter-host",
			capacitymetrics.Interval: capacityTestInterval,
		}
		if err := f.conn.Exec(
			t.Context(),
			`INSERT INTO otel_metrics_gauge (ResourceAttributes,MetricName,Attributes,TimeUnix,Value)
VALUES (?,?,?,fromUnixTimestamp64Milli(?),?)`,
			attrs,
			metric,
			labels,
			when.UnixMilli(),
			value,
		); err != nil {
			t.Fatal(err)
		}
	}
	manifest := func(when time.Time, count float64) {
		insert(capacitymetrics.Pods, when, count, map[string]string{capacitymetrics.Source: source})
	}
	point := func(when time.Time, pod, node, env, build string, cpu, memory float64) {
		labels := map[string]string{
			capacitymetrics.Source:       source,
			capacitymetrics.PodUID:       pod,
			capacitymetrics.Node:         node,
			capacitymetrics.Workspace:    testWorkspaceID,
			capacitymetrics.Organization: "organization-a",
			capacitymetrics.Environment:  env,
			capacitymetrics.Resource:     testResourceID,
			capacitymetrics.Build:        build,
		}
		insert(capacitymetrics.CPU, when, cpu, labels)
		insert(capacitymetrics.Memory, when, memory, labels)
	}
	if sample := capacitySampleForTest(t, f, cluster); sample != nil {
		t.Fatalf("empty coverage=%+v", sample)
	}
	point(at, "runtime", capacityTestNodeA, testEnvironmentID, "", 0.8, 256<<20)
	point(at, "build", capacityTestNodeB, "", "build-a", 2, 512<<20)
	manifest(at, 2)
	// Duplicate delivery does not change sample membership or totals.
	point(at, "runtime", capacityTestNodeA, testEnvironmentID, "", 0.8, 256<<20)
	newer := at.Add(time.Minute)
	manifest(newer, 2)
	point(newer, "runtime", capacityTestNodeA, testEnvironmentID, "", 0.2, 128<<20)
	sample := capacitySampleForTest(t, f, cluster)
	if !sample.At.Equal(at) {
		t.Fatalf("partial latest collection selected: %v", sample.At)
	}
	totals, err := f.client.CapacityTotals(
		t.Context(),
		*sample,
		CapacityScope{Group: CapacityByResource, Workspace: testWorkspaceID, Environment: testOtherEnvironmentID},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(totals) != 1 || reservedAmounts(totals[0]) != [4]int64{0, 0, 2000, 512 << 20} {
		t.Fatalf("environment/build scope=%+v", totals)
	}
	totals, err = f.client.CapacityTotals(t.Context(), *sample, CapacityScope{Group: CapacityByWorkspace})
	if err != nil {
		t.Fatal(err)
	}
	duplicateSafe := len(totals) == 1 && totals[0].Resources == 1
	if !duplicateSafe || reservedCPU(totals[0]) != [2]int64{800, 2000} {
		t.Fatalf("duplicate delivery/resource identity=%+v", totals)
	}
	nodes, err := f.client.CapacityTotals(
		t.Context(),
		*sample,
		CapacityScope{Group: CapacityByNode, Node: capacityTestNodeB},
	)
	if err != nil {
		t.Fatal(err)
	}
	observedNode := len(nodes) == 1 && nodes[0].Node == capacityTestNodeB
	if !observedNode || nodes[0].BuildCPU != 2000 {
		t.Fatalf("observed node was replaced by exporter host: %+v", nodes)
	}
	pinnedID := sample.ID()
	// Completing a newer cohort removes the departed build, rather than retaining
	// each pod's last gauge forever. It also handles an entirely empty cluster.
	point(newer, "build", capacityTestNodeB, "", "build-a", 1, 256<<20)
	sample = capacitySampleForTest(t, f, cluster)
	if !sample.At.Equal(newer) {
		t.Fatalf("completed latest=%+v %v", sample, err)
	}
	pinned, pinErr := f.client.CapacitySampleAt(t.Context(), cluster, pinnedID)
	if pinErr != nil {
		t.Fatal(pinErr)
	}
	pinnedCPU := int64(0)
	for _, name := range []string{capacityTestNodeA, capacityTestNodeB} {
		consumers, nodeErr := f.client.CapacityConsumers(
			t.Context(),
			pinned,
			CapacityConsumerQuery{Node: name, Limit: 10},
		)
		if nodeErr != nil {
			t.Fatal(nodeErr)
		}
		pinnedCPU += consumers.NodeCPU
	}
	if pinnedCPU != 2800 || pinned.ID() != pinnedID {
		t.Fatalf("new collection replaced pinned reservations: %+v %d", pinned, pinnedCPU)
	}
	empty := newer.Add(time.Second)
	manifest(empty, 0)
	sample = capacitySampleForTest(t, f, cluster)
	totals, err = f.client.CapacityTotals(t.Context(), *sample, CapacityScope{Group: CapacityByWorkspace})
	if err != nil {
		t.Fatal(err)
	}
	if !sample.At.Equal(empty) || len(totals) != 0 {
		t.Fatalf("empty complete collection retains old pods: %+v %+v", sample, totals)
	}
	if sample = capacitySampleForTest(t, f, "other-cluster"); sample != nil {
		t.Fatalf("cross-cluster coverage=%+v", sample)
	}
}

func TestNodeConsumersGroupByNamespaceAndKeepWholeNodeTotals(t *testing.T) {
	t.Parallel()
	f := newQueryFixture(t)
	const cluster, source = "drill-cluster", "drill-source"
	at := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Minute)
	insert := func(metric string, value float64, labels map[string]string) {
		t.Helper()
		attrs := map[string]string{
			workspaceAttributeKey:    systemtenant.WorkspaceID,
			retentionAttributeKey:    "1",
			capacityClusterAttribute: cluster,
			capacitymetrics.Interval: capacityTestInterval,
		}
		if err := f.conn.Exec(t.Context(), `INSERT INTO otel_metrics_gauge
(ResourceAttributes,MetricName,Attributes,TimeUnix,Value) VALUES (?,?,?,fromUnixTimestamp64Milli(?),?)`,
			attrs, metric, labels, at.UnixMilli(), value); err != nil {
			t.Fatal(err)
		}
	}
	const envA, kubeSystem = "env-a", "kube-system"
	pods := []struct {
		workspace, resource, namespace, build string
		cpu                                   float64
	}{
		{testWorkspaceID, testResourceID, envA, "", 0.3},
		{testWorkspaceID, "", envA, "", 0.05},
		{testOtherWorkspaceID, "other-resource", "env-b", "", 0.7},
		{testWorkspaceID, testResourceID, "loco-builds", "build-1", 0.2},
		{"", "", kubeSystem, "", 0.1},
	}
	insert(capacitymetrics.Pods, float64(len(pods)), map[string]string{capacitymetrics.Source: source})
	for i, pod := range pods {
		labels := map[string]string{
			capacitymetrics.Source:    source,
			capacitymetrics.PodUID:    strconv.Itoa(i),
			capacitymetrics.Node:      capacityTestNodeA,
			capacitymetrics.Workspace: pod.workspace,
			capacitymetrics.Resource:  pod.resource,
			capacitymetrics.Namespace: pod.namespace,
			capacitymetrics.Build:     pod.build,
		}
		insert(capacitymetrics.CPU, pod.cpu, labels)
		insert(capacitymetrics.Memory, 1<<20, labels)
	}
	sample := capacitySampleForTest(t, f, cluster)
	if sample == nil {
		t.Fatal("collection incomplete")
	}
	page, err := f.client.CapacityConsumers(
		t.Context(),
		*sample,
		CapacityConsumerQuery{Node: capacityTestNodeA, Workspace: testWorkspaceID, Limit: 10},
	)
	if err != nil {
		t.Fatal(err)
	}
	if page.NodeCPU != 1350 {
		t.Fatalf("node total followed the workspace filter: %+v", page)
	}
	// The workspace's pods without a resource form their own unnamed consumer.
	if got := consumerKeys(page.Top); got != fmt.Sprint([][2]any{{testResourceID, 500}, {"", 50}}) {
		t.Fatalf("workspace consumers: %s", got)
	}
	page, err = f.client.CapacityConsumers(
		t.Context(),
		*sample,
		CapacityConsumerQuery{Node: capacityTestNodeA, Limit: 10},
	)
	if err != nil {
		t.Fatal(err)
	}
	// Builds count in the namespace they run in, which belongs to no workspace.
	namespaces := fmt.Sprint([][2]any{{"env-b", 700}, {envA, 350}, {"loco-builds", 200}, {kubeSystem, 100}})
	if got := consumerKeys(page.Top); got != namespaces || page.NodeResources != 2 {
		t.Fatalf("node namespaces: %s %+v", got, page)
	}
	if page.Top[1].Workspace != testWorkspaceID || page.Top[2].Workspace != "" {
		t.Fatalf("namespace workspaces: %+v", page.Top)
	}
	query := CapacityConsumerQuery{Node: capacityTestNodeA, Limit: 10, Search: "KUBE"}
	page, err = f.client.CapacityConsumers(t.Context(), *sample, query)
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || page.Consumers[0].Resource != kubeSystem {
		t.Fatalf("namespace search: %+v", page)
	}
}

func consumerKeys(rows []CapacityTotals) string {
	keys := make([][2]any, 0, len(rows))
	for _, row := range rows {
		keys = append(keys, [2]any{row.Resource, row.CPU})
	}
	return fmt.Sprint(keys)
}

func TestNodeCapacityRetainsMissingDimensionsAndOwnFreshness(t *testing.T) {
	t.Parallel()
	f := newQueryFixture(t)
	at := time.Now().UTC().Truncate(time.Millisecond)
	for _, row := range []struct {
		node, metric string
		at           time.Time
		value        float64
	}{
		{capacityTestNodeA, "k8s.node.allocatable_cpu", at, 4},
		{capacityTestNodeA, "k8s.node.allocatable_memory", at, 8 << 30},
		{capacityTestNodeA, "k8s.node.condition_ready", at, 1},
		{capacityTestNodeB, "k8s.node.allocatable_cpu", at.Add(-10 * time.Minute), 2},
		{"unknown-node", "k8s.node.condition_ready", at, -1},
	} {
		attrs := map[string]string{
			workspaceAttributeKey:    systemtenant.WorkspaceID,
			retentionAttributeKey:    "1",
			capacityClusterAttribute: "native-cluster",
			nativeNodeAttribute:      row.node,
			capacitymetrics.Interval: capacityTestInterval,
		}
		if err := f.conn.Exec(
			t.Context(),
			`INSERT INTO otel_metrics_gauge (ResourceAttributes,MetricName,TimeUnix,Value)
VALUES (?,?,fromUnixTimestamp64Milli(?),?)`,
			attrs,
			row.metric,
			row.at.UnixMilli(),
			row.value,
		); err != nil {
			t.Fatal(err)
		}
	}
	page, err := f.client.CapacityNodes(t.Context(), "native-cluster", "", false, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	rows := page.Nodes
	if len(rows) != 3 {
		t.Fatalf("nodes=%+v", rows)
	}
	for _, row := range rows {
		switch row.Name {
		case capacityTestNodeA:
			if nativeNode(row) != "cpu=4000 memory=8589934592 ready=true stale=false" {
				t.Fatalf("fresh node=%+v", row)
			}
		case "unknown-node":
			if row.Ready != nil {
				t.Fatalf("receiver unknown condition was treated as ready: %+v", row)
			}
		case capacityTestNodeB:
			if nativeNode(row) != "cpu=2000 memory=- ready=- stale=true" {
				t.Fatalf("missing dimensions represented as zero=%+v", row)
			}
		}
	}
}

func TestCapacityKeepsClustersAndInventoriesIndependent(t *testing.T) {
	t.Parallel()
	f := newQueryFixture(t)
	at := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Minute)
	const source = "fleet-source"
	insert := func(cluster, metric string, value float64, labels map[string]string) {
		t.Helper()
		attrs := map[string]string{
			workspaceAttributeKey:    systemtenant.WorkspaceID,
			retentionAttributeKey:    "1",
			capacityClusterAttribute: cluster,
			nativeNodeAttribute:      capacityTestNodeA,
			capacitymetrics.Interval: capacityTestInterval,
		}
		if err := f.conn.Exec(t.Context(), `INSERT INTO otel_metrics_gauge
(ResourceAttributes,MetricName,Attributes,TimeUnix,Value) VALUES (?,?,?,fromUnixTimestamp64Milli(?),?)`,
			attrs, metric, labels, at.UnixMilli(), value); err != nil {
			t.Fatal(err)
		}
	}
	labels := map[string]string{
		capacitymetrics.Source:      source,
		capacitymetrics.PodUID:      "same-uid",
		capacitymetrics.Node:        capacityTestNodeA,
		capacitymetrics.Workspace:   testWorkspaceID,
		capacitymetrics.Resource:    testResourceID,
		capacitymetrics.Environment: testEnvironmentID,
	}
	for _, cluster := range []string{capacityFleetRuntime, capacityFleetBuild, capacityFleetPartial, capacityFleetEmpty} {
		insert(cluster, "k8s.node.allocatable_cpu", 4, nil)
		expected := 1.0
		if cluster == capacityFleetEmpty {
			expected = 0
		}
		insert(cluster, capacitymetrics.Pods, expected, map[string]string{capacitymetrics.Source: source})
		if cluster == capacityFleetEmpty {
			continue
		}
		points := map[string]string{}
		maps.Copy(points, labels)
		if cluster == capacityFleetBuild {
			points[capacitymetrics.Environment] = ""
			points[capacitymetrics.Build] = "standalone-build"
		}
		insert(cluster, capacitymetrics.CPU, 0.5, points)
		if cluster != capacityFleetPartial {
			insert(cluster, capacitymetrics.Memory, 128<<20, points)
		}
	}
	for cluster, requested := range map[string]int64{
		capacityFleetRuntime: 500, capacityFleetBuild: 500, capacityFleetEmpty: 0,
		capacityFleetPartial: -1, "fleet-missing": -1,
	} {
		page, err := f.client.CapacityNodes(t.Context(), cluster, "", false, 10, 0)
		if err != nil {
			t.Fatal(err)
		}
		if requested < 0 {
			if page.Sample != nil {
				t.Fatalf("unknown cluster %s presented as complete: %+v", cluster, page)
			}
			continue
		}
		oneNode := page.Sample != nil && len(page.Nodes) == 1
		if !oneNode || page.Nodes[0].RequestedCPU != requested {
			t.Fatalf("cluster %s reservations=%+v", cluster, page)
		}
	}
	samples, err := f.client.CapacitySamples(
		t.Context(),
		[]string{capacityFleetRuntime, capacityFleetBuild, capacityFleetPartial, capacityFleetEmpty},
	)
	if err != nil {
		t.Fatal(err)
	}
	totals, err := f.client.CapacityInventory(
		t.Context(),
		samples,
		CapacityScope{
			Group:       CapacityByResource,
			Workspace:   testWorkspaceID,
			Environment: testEnvironmentID,
			Resources:   []string{testResourceID},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	merged := len(samples) == 3 && len(totals) == 1 && totals[0].Resources == 1
	if !merged || reservedCPU(totals[0]) != [2]int64{500, 500} {
		t.Fatalf("inventory duplicates cross-cluster UID or mixes builds: %+v %+v", samples, totals)
	}
	runtime, err := f.client.CapacitySamples(t.Context(), []string{capacityFleetRuntime})
	if err != nil {
		t.Fatal(err)
	}
	totals, err = f.client.CapacityInventory(
		t.Context(),
		runtime,
		CapacityScope{Group: CapacityByWorkspace, Workspaces: []string{}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(totals) != 0 {
		t.Fatalf("empty authorized workspace set leaked totals: %+v", totals)
	}
}

func capacitySampleForTest(t *testing.T, f *queryFixture, cluster string) *CapacitySample {
	t.Helper()
	samples, err := f.client.capacitySamples(t.Context(), []string{cluster})
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) == 0 {
		return nil
	}
	return &samples[0]
}

func reservedAmounts(row CapacityTotals) [4]int64 {
	return [4]int64{row.CPU, row.Memory, row.BuildCPU, row.BuildMemory}
}

func reservedCPU(row CapacityTotals) [2]int64 { return [2]int64{row.CPU, row.BuildCPU} }

// nativeNode renders a node's native capacity, with "-" for an unreported dimension.
func nativeNode(node NodeCapacity) string {
	value := func(v *int64) string {
		if v == nil {
			return "-"
		}
		return strconv.FormatInt(*v, 10)
	}
	ready := "-"
	if node.Ready != nil {
		ready = strconv.FormatBool(*node.Ready)
	}
	return fmt.Sprintf("cpu=%s memory=%s ready=%s stale=%t", value(node.CPU), value(node.Memory), ready, node.Stale)
}

func TestCapacitySampleSearchPassesIncompleteCollectionsInOneQuery(t *testing.T) {
	t.Parallel()
	f := newQueryFixture(t)
	const cluster, source, incomplete = "many-incomplete", "batch-source", capacityDepth - 1
	complete := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Hour)
	insert := func(at time.Time, metric string, value float64) {
		t.Helper()
		attrs := map[string]string{
			workspaceAttributeKey:    systemtenant.WorkspaceID,
			retentionAttributeKey:    "1",
			capacityClusterAttribute: cluster,
			capacitymetrics.Interval: capacityTestInterval,
		}
		labels := map[string]string{capacitymetrics.Source: source}
		if metric != capacitymetrics.Pods {
			labels[capacitymetrics.PodUID] = "batch-uid"
			labels[capacitymetrics.Node] = capacityTestNodeA
		}
		if err := f.conn.Exec(t.Context(), `INSERT INTO otel_metrics_gauge
(ResourceAttributes,MetricName,Attributes,TimeUnix,Value) VALUES (?,?,?,fromUnixTimestamp64Milli(?),?)`,
			attrs, metric, labels, at.UnixMilli(), value); err != nil {
			t.Fatal(err)
		}
	}
	insert(complete, capacitymetrics.Pods, 1)
	insert(complete, capacitymetrics.CPU, 0.5)
	insert(complete, capacitymetrics.Memory, 128<<20)
	// Each newer collection lost its memory point.
	for i := 1; i <= incomplete; i++ {
		at := complete.Add(time.Duration(i) * time.Minute)
		insert(at, capacitymetrics.Pods, 1)
		insert(at, capacitymetrics.CPU, 0.5)
	}
	comment := "capacity-search-" + uuid.NewString()
	ctx := chdriver.Context(t.Context(), chdriver.WithSettings(chdriver.Settings{"log_comment": comment}))
	samples, err := f.client.capacitySamples(ctx, []string{cluster})
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) != 1 || !samples[0].At.Equal(complete) {
		t.Fatalf("newest complete collection: %+v", samples)
	}
	if err = f.conn.Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	var queries uint64
	if err = f.conn.QueryRow(t.Context(), `SELECT count() FROM system.query_log
WHERE log_comment=? AND type='QueryFinish'`, comment).Scan(&queries); err != nil {
		t.Fatal(err)
	}
	if queries != 1 {
		t.Fatalf("%d queries to pass %d incomplete collections", queries, incomplete)
	}
}

// Names and matches of a workspace's resources reach the query as external tables.
func TestWorkspaceResourcesSortAndSearchByNameAcrossThousandsOfResources(t *testing.T) {
	t.Parallel()
	const resources, cluster, source = 7000, "many-resources-cluster", "many-resources-source"
	f := newQueryFixture(t)
	at := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Minute)
	attrs := map[string]string{
		workspaceAttributeKey: systemtenant.WorkspaceID, retentionAttributeKey: "1",
		capacityClusterAttribute: cluster, capacitymetrics.Interval: capacityTestInterval,
	}
	batch, err := f.conn.PrepareBatch(t.Context(),
		"INSERT INTO otel_metrics_gauge (ResourceAttributes,MetricName,Attributes,TimeUnix,Value)")
	if err != nil {
		t.Fatal(err)
	}
	if err = batch.Append(attrs, capacitymetrics.Pods, map[string]string{capacitymetrics.Source: source}, at,
		float64(resources)); err != nil {
		t.Fatal(err)
	}
	ids, names := make([]string, resources), make([]string, resources)
	for i := range resources {
		ids[i] = fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
		names[i] = fmt.Sprintf("service-%04d", resources-i)
		labels := map[string]string{
			capacitymetrics.Source:    source,
			capacitymetrics.PodUID:    strconv.Itoa(i),
			capacitymetrics.Node:      capacityTestNodeA,
			capacitymetrics.Workspace: testWorkspaceID,
			capacitymetrics.Resource:  ids[i],
			capacitymetrics.Namespace: "env",
		}
		if err = batch.Append(attrs, capacitymetrics.CPU, labels, at, 0.1); err != nil {
			t.Fatal(err)
		}
		if err = batch.Append(attrs, capacitymetrics.Memory, labels, at, float64(1<<20)); err != nil {
			t.Fatal(err)
		}
	}
	if err = batch.Send(); err != nil {
		t.Fatal(err)
	}
	sample := capacitySampleForTest(t, f, cluster)
	if sample == nil {
		t.Fatal("collection incomplete")
	}
	base := CapacityConsumerQuery{Node: capacityTestNodeA, Workspace: testWorkspaceID, Limit: 10}
	sorted := base
	sorted.Sort, sorted.Ascending, sorted.NameIDs, sorted.Names = nameSort, true, ids, names
	page, err := f.client.CapacityConsumers(t.Context(), *sample, sorted)
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != resources {
		t.Fatalf("sorted by name: total=%d", page.Total)
	}
	// The lowest names belong to the last resources, so a mispaired name shows in the first page.
	for i, row := range page.Consumers {
		if want := ids[resources-1-i]; row.Resource != want {
			t.Fatalf("row %d is %s, want %s", i, row.Resource, want)
		}
	}
	searched := base
	searched.Search, searched.Matches = "service", ids
	page, err = f.client.CapacityConsumers(t.Context(), *sample, searched)
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != resources {
		t.Fatalf("searched by name: total=%d", page.Total)
	}
}

const nameSort = "name"

func TestNodeNamespacesSortAndSearchByWorkspaceAndEnvironmentName(t *testing.T) {
	t.Parallel()
	f := newQueryFixture(t)
	const cluster, source = "owner-names-cluster", "owner-names-source"
	const prod, staging = "aaaaaaaa-0000-4000-8000-000000000001", "aaaaaaaa-0000-4000-8000-000000000002"
	at := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Minute)
	attrs := map[string]string{
		workspaceAttributeKey: systemtenant.WorkspaceID, retentionAttributeKey: "1",
		capacityClusterAttribute: cluster, capacitymetrics.Interval: capacityTestInterval,
	}
	insert := func(metric string, value float64, labels map[string]string) {
		t.Helper()
		if err := f.conn.Exec(t.Context(), `INSERT INTO otel_metrics_gauge
(ResourceAttributes,MetricName,Attributes,TimeUnix,Value) VALUES (?,?,?,fromUnixTimestamp64Milli(?),?)`,
			attrs, metric, labels, at.UnixMilli(), value); err != nil {
			t.Fatal(err)
		}
	}
	pods := []struct{ workspace, environment, namespace string }{
		{testWorkspaceID, prod, "ns-1"},
		{testOtherWorkspaceID, prod, "ns-2"},
		{testWorkspaceID, staging, "ns-3"},
		{"", "", "ns-4"},
	}
	insert(capacitymetrics.Pods, float64(len(pods)), map[string]string{capacitymetrics.Source: source})
	for i, pod := range pods {
		labels := map[string]string{
			capacitymetrics.Source:      source,
			capacitymetrics.PodUID:      strconv.Itoa(i),
			capacitymetrics.Node:        capacityTestNodeA,
			capacitymetrics.Workspace:   pod.workspace,
			capacitymetrics.Environment: pod.environment,
			capacitymetrics.Namespace:   pod.namespace,
		}
		insert(capacitymetrics.CPU, 0.1, labels)
		insert(capacitymetrics.Memory, 1<<20, labels)
	}
	sample := capacitySampleForTest(t, f, cluster)
	if sample == nil {
		t.Fatal("collection incomplete")
	}
	const firstName = "alpha"
	environments := map[string]string{prod: "production", staging: "staging"}
	read := func(q CapacityConsumerQuery) string {
		t.Helper()
		q.Node, q.Limit, q.EnvironmentNames = capacityTestNodeA, 10, environments
		page, err := f.client.CapacityConsumers(t.Context(), *sample, q)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(page.Consumers))
		for _, row := range page.Consumers {
			ids = append(ids, row.Resource)
		}
		return fmt.Sprint(ids, page.Total)
	}
	shared := map[string]string{testWorkspaceID: "shop", testOtherWorkspaceID: "shop"}
	// A workspace name shared by two workspaces ties on environment name, then on namespace ID.
	// A namespace without a workspace sorts by its own ID.
	if got := read(
		CapacityConsumerQuery{Sort: nameSort, Ascending: true, WorkspaceNames: shared},
	); got != "[ns-4 ns-1 ns-2 ns-3] 4" {
		t.Fatalf("ascending: %s", got)
	}
	if got := read(CapacityConsumerQuery{Sort: nameSort, WorkspaceNames: shared}); got != "[ns-3 ns-1 ns-2 ns-4] 4" {
		t.Fatalf("descending: %s", got)
	}
	renamed := map[string]string{testWorkspaceID: "zeta", testOtherWorkspaceID: firstName}
	if got := read(
		CapacityConsumerQuery{Sort: nameSort, Ascending: true, WorkspaceNames: renamed},
	); got != "[ns-2 ns-4 ns-1 ns-3] 4" {
		t.Fatalf("renamed: %s", got)
	}
	mixedCase := map[string]string{testWorkspaceID: "Zeta", testOtherWorkspaceID: firstName}
	if got := read(
		CapacityConsumerQuery{Sort: nameSort, Ascending: true, WorkspaceNames: mixedCase},
	); got != "[ns-2 ns-4 ns-1 ns-3] 4" {
		t.Fatalf("mixed case: %s", got)
	}
	accented := map[string]string{testWorkspaceID: "Écurie", testOtherWorkspaceID: "zèbre"}
	if got := read(CapacityConsumerQuery{Search: "écurie", WorkspaceNames: accented}); got != "[ns-1 ns-3] 2" {
		t.Fatalf("accented search: %s", got)
	}
	// Only a workspace's namespaces carry the separator in their label.
	if got := read(
		CapacityConsumerQuery{Search: "/", Sort: nameSort, Ascending: true, WorkspaceNames: renamed},
	); got != "[ns-2 ns-1 ns-3] 3" {
		t.Fatalf("separator search: %s", got)
	}
	// An environment name matches even when no workspace name resolves.
	if got := read(CapacityConsumerQuery{Search: "stag"}); got != "[ns-3] 1" {
		t.Fatalf("environment-only search: %s", got)
	}
	for search, want := range map[string]string{
		firstName: "[ns-2] 1", "PRODUCTION": "[ns-2 ns-1] 2", "zeta / stag": "[ns-3] 1", "ns-4": "[ns-4] 1",
	} {
		if got := read(
			CapacityConsumerQuery{Search: search, Sort: nameSort, Ascending: true, WorkspaceNames: renamed},
		); got != want {
			t.Fatalf("search %q: %s, want %s", search, got, want)
		}
	}
}

// Every workspace ID keeps its own name when thousands of names reach the query.
func TestNodeNamespacesPairEveryWorkspaceWithItsNameAcrossManyWorkspaces(t *testing.T) {
	t.Parallel()
	const namespaces, cluster, source = 3000, "many-workspaces-cluster", "many-workspaces-source"
	f := newQueryFixture(t)
	at := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Minute)
	attrs := map[string]string{
		workspaceAttributeKey: systemtenant.WorkspaceID, retentionAttributeKey: "1",
		capacityClusterAttribute: cluster, capacitymetrics.Interval: capacityTestInterval,
	}
	batch, err := f.conn.PrepareBatch(t.Context(),
		"INSERT INTO otel_metrics_gauge (ResourceAttributes,MetricName,Attributes,TimeUnix,Value)")
	if err != nil {
		t.Fatal(err)
	}
	if err = batch.Append(attrs, capacitymetrics.Pods, map[string]string{capacitymetrics.Source: source}, at,
		float64(namespaces)); err != nil {
		t.Fatal(err)
	}
	workspaces := make(map[string]string, namespaces)
	for i := range namespaces {
		workspace := fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
		workspaces[workspace] = fmt.Sprintf("workspace-%04d", namespaces-i)
		labels := map[string]string{
			capacitymetrics.Source:    source,
			capacitymetrics.PodUID:    strconv.Itoa(i),
			capacitymetrics.Node:      capacityTestNodeA,
			capacitymetrics.Workspace: workspace,
			capacitymetrics.Namespace: fmt.Sprintf("namespace-%04d", i),
		}
		if err = batch.Append(attrs, capacitymetrics.CPU, labels, at, 0.1); err != nil {
			t.Fatal(err)
		}
		if err = batch.Append(attrs, capacitymetrics.Memory, labels, at, float64(1<<20)); err != nil {
			t.Fatal(err)
		}
	}
	if err = batch.Send(); err != nil {
		t.Fatal(err)
	}
	sample := capacitySampleForTest(t, f, cluster)
	if sample == nil {
		t.Fatal("collection incomplete")
	}
	const pageSize = 10
	page, err := f.client.CapacityConsumers(t.Context(), *sample, CapacityConsumerQuery{
		Node: capacityTestNodeA, Limit: pageSize, Sort: "name", Ascending: true, WorkspaceNames: workspaces,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The lowest names belong to the highest-numbered namespaces.
	for i, row := range page.Consumers {
		if want := fmt.Sprintf("namespace-%04d", namespaces-1-i); row.Resource != want {
			t.Fatalf("row %d is %s, want %s", i, row.Resource, want)
		}
	}
}

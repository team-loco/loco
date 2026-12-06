package telemetry

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/capacitymetrics"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/systemtenant"
	"github.com/team-loco/loco/tests/e2e/platform"
	corev1 "k8s.io/api/core/v1"
)

// CPU in millicores and memory in MiB requested by the proof pod's containers and the service's replica.
const (
	initCPU, initMemoryMi       = 200, 256
	runtimeCPU, runtimeMemoryMi = 100, 128
	serviceCPU, serviceMemoryMi = 100, 128
)

func TestEffectivePodRequestsReachClickHouse(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	dir := t.TempDir()
	const resourceName = "capacity-proof"
	platform.WriteLocoFile(
		t,
		dir,
		locofile.File{
			Partial:  resourceName,
			Services: map[string]locofile.Service{resourceName: platform.ImageService(p.PublicImage)},
		},
	)
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	resource := w.ResourceID(t, resourceName)
	name := "init-capacity-" + platform.RandomHex(4)
	p.MustApply(t, fmt.Sprintf(`apiVersion: v1
kind: Pod
metadata:
 name: %s
 namespace: %s
 labels:
  app.kubernetes.io/managed-by: loco-controller
  loco.io/organization-id: %s
  loco.io/workspace-id: %s
  loco.io/environment-id: %s
  loco.io/resource-id: %s
spec:
 restartPolicy: Always
 securityContext:
  runAsNonRoot: true
  seccompProfile: {type: RuntimeDefault}
 initContainers:
 - name: init
   image: %s
   command: [sh, -c, 'exit 0']
   resources:
    requests: {cpu: %dm, memory: %dMi}
   securityContext: &security
    allowPrivilegeEscalation: false
    capabilities: {drop: [ALL]}
 containers:
 - name: runtime
   image: %s
   resources:
    requests: {cpu: %dm, memory: %dMi}
   securityContext: *security
`, name, w.Namespace, w.OrgID, w.ID, w.EnvironmentID, resource, p.PublicImage, initCPU, initMemoryMi,
		p.PublicImage, runtimeCPU, runtimeMemoryMi))
	t.Cleanup(func() {
		if _, err := p.Kubectl(
			context.Background(),
			"-n",
			w.Namespace,
			"delete",
			"pod",
			name,
			"--ignore-not-found",
		); err != nil {
			t.Error(err)
		}
	})
	p.MustKubectl(t, "-n", w.Namespace, "wait", "--for=condition=Ready", "pod/"+name, "--timeout=2m")
	var pod corev1.Pod
	p.MustGet(t, &pod, "-n", w.Namespace, "pod", name)
	var source, captured string
	platform.Eventually(
		t,
		3*time.Minute,
		"effective init-container requests reach ClickHouse",
		func(ctx context.Context) error {
			rows, err := p.ClickHouse(
				ctx,
				fmt.Sprintf(
					`SELECT DISTINCT Attributes['source_id'],toString(toUnixTimestamp64Milli(TimeUnix)),MetricName,Value,
Attributes['workspace_id'],Attributes['environment_id'],Attributes['resource_id'],Attributes['node']
FROM otel_metrics_gauge WHERE bitAnd(Flags,1)=0 AND WorkspaceId='%s' AND ResourceAttributes['loco.cluster.id']='%s'
AND Attributes['pod_uid']='%s' AND MetricName IN ('%s','%s')
ORDER BY TimeUnix DESC LIMIT 2`,
					systemtenant.WorkspaceID,
					p.ClusterID,
					pod.UID,
					capacitymetrics.CPU,
					capacitymetrics.Memory,
				),
			)
			if err != nil {
				return err
			}
			if len(rows) != 2 {
				return fmt.Errorf("received %d request dimensions", len(rows))
			}
			expected := map[string]float64{
				capacitymetrics.CPU:    initCPU / 1000.0,
				capacitymetrics.Memory: initMemoryMi << 20,
			}
			seen := map[string]bool{}
			for _, row := range rows {
				seen[row[2]] = true
				value, err := strconv.ParseFloat(row[3], 64)
				if err != nil {
					return err
				}
				scopeMatches := row[4] == w.ID && row[5] == w.EnvironmentID
				placementMatches := row[6] == resource && row[7] == pod.Spec.NodeName
				identityMatches := scopeMatches && placementMatches
				if value != expected[row[2]] || !identityMatches {
					return fmt.Errorf("capacity metric lost effective requests or identity: %v", row)
				}
			}
			if !seen[capacitymetrics.CPU] || !seen[capacitymetrics.Memory] {
				return fmt.Errorf("missing request dimension: %v", rows)
			}
			source, captured = rows[0][0], rows[0][1]
			return completeCapacitySample(ctx, source, captured)
		},
	)
	reservedCPU, reservedMemory := readEffectiveResourceReservations(t, w, resource, pod.Spec.NodeName)
	p.MustKubectl(t, "-n", w.Namespace, "delete", "pod", name, "--wait=true")
	platform.Eventually(
		t,
		3*time.Minute,
		"next complete collection excludes the deleted pod",
		func(ctx context.Context) error {
			rows, err := p.ClickHouse(
				ctx,
				fmt.Sprintf(`SELECT Attributes['source_id'],toString(toUnixTimestamp64Milli(TimeUnix))
FROM otel_metrics_gauge WHERE bitAnd(Flags,1)=0 AND WorkspaceId='%s' AND ResourceAttributes['loco.cluster.id']='%s'
AND MetricName='%s' AND TimeUnix>fromUnixTimestamp64Milli(%s) ORDER BY TimeUnix DESC LIMIT 1`,
					systemtenant.WorkspaceID, p.ClusterID, capacitymetrics.Pods, captured),
			)
			if err != nil {
				return err
			}
			if len(rows) != 1 {
				return errors.New("no newer capacity collection")
			}
			if err = completeCapacitySample(ctx, rows[0][0], rows[0][1]); err != nil {
				return err
			}
			count, err := p.ClickHouseCount(ctx, fmt.Sprintf(`SELECT count() FROM otel_metrics_gauge
WHERE bitAnd(Flags,1)=0 AND WorkspaceId='%s' AND ResourceAttributes['loco.cluster.id']='%s'
AND Attributes['source_id']='%s'
AND TimeUnix=fromUnixTimestamp64Milli(%s) AND Attributes['pod_uid']='%s'`,
				systemtenant.WorkspaceID, p.ClusterID, rows[0][0], rows[0][1], pod.UID))
			if err != nil {
				return err
			}
			if count != 0 {
				return errors.New("deleted pod remains in current capacity collection")
			}
			return nil
		},
	)
	platform.Eventually(
		t,
		3*time.Minute,
		"deleted pod leaves the resource allocation API",
		func(ctx context.Context) error {
			rows, err := p.User.Resource.ListResourceAllocations(ctx, &resourcev1.ListResourceAllocationsRequest{
				WorkspaceId: w.ID, EnvironmentId: w.EnvironmentID, ResourceIds: []string{resource},
			})
			if err != nil {
				return err
			}
			if len(rows.GetResources()) != 1 {
				return fmt.Errorf("resource reservations unavailable: %v", rows)
			}
			row := rows.GetResources()[0]
			if row.GetCpuMillicores() != reservedCPU-initCPU ||
				row.GetMemoryBytes() != reservedMemory-initMemoryMi<<20 {
				return fmt.Errorf(
					"deleted init pod still counted: before=%dm/%dB after=%dm/%dB",
					reservedCPU, reservedMemory, row.GetCpuMillicores(), row.GetMemoryBytes(),
				)
			}
			t.Logf(
				"real pod deletion through collector, ClickHouse and resource RPC: %dm/%dB -> %dm/%dB",
				reservedCPU, reservedMemory, row.GetCpuMillicores(), row.GetMemoryBytes(),
			)
			return nil
		},
	)
	t.Logf(
		"%dm/%dMi init request reached ClickHouse; next complete collection excludes the deleted pod",
		initCPU, initMemoryMi,
	)
}

func completeCapacitySample(ctx context.Context, source, captured string) error {
	rows, err := p.ClickHouse(ctx, fmt.Sprintf(
		`SELECT uniqExactIf(Attributes['pod_uid'],MetricName='%s'),
uniqExactIf(Attributes['pod_uid'],MetricName='%s'),maxIf(Value,MetricName='%s')
FROM otel_metrics_gauge WHERE bitAnd(Flags,1)=0 AND WorkspaceId='%s' AND ResourceAttributes['loco.cluster.id']='%s'
AND Attributes['source_id']='%s' AND TimeUnix=fromUnixTimestamp64Milli(%s)
AND MetricName IN ('%s','%s','%s')`,
		capacitymetrics.CPU,
		capacitymetrics.Memory,
		capacitymetrics.Pods,
		systemtenant.WorkspaceID,
		p.ClusterID,
		source,
		captured,
		capacitymetrics.CPU,
		capacitymetrics.Memory,
		capacitymetrics.Pods,
	))
	if err != nil {
		return err
	}
	if len(rows) != 1 {
		return errors.New("capacity collection is missing")
	}
	if rows[0][0] != rows[0][2] || rows[0][1] != rows[0][2] {
		return fmt.Errorf("capacity collection is partial: %v", rows)
	}
	return nil
}

// nodeHasNamespaces reads namespaces and their pods both on one node and across the cluster.
func nodeHasNamespaces(ctx context.Context, w *platform.Workspace, node, sample string) error {
	for _, selected := range []string{node, ""} {
		for namespace, workspace := range map[string]string{"kube-system": "", w.Namespace: w.ID} {
			page, err := p.Admin.ClusterAdmin.GetNodeAllocations(ctx, &clusterv1.GetNodeAllocationsRequest{
				ClusterId: p.ClusterID, Node: selected, Query: namespace, SampleId: sample,
			})
			if err != nil {
				return err
			}
			found := slices.ContainsFunc(page.GetConsumers(), func(c *clusterv1.AllocationConsumer) bool {
				return c.GetId() == namespace && c.GetWorkspaceId() == workspace && c.GetCpuMillicores() > 0
			})
			if !found {
				return fmt.Errorf("namespace %s missing from the node's namespaces: %v", namespace, page)
			}
			pods, readErr := p.Admin.ClusterAdmin.GetNodeAllocations(ctx, &clusterv1.GetNodeAllocationsRequest{
				ClusterId: p.ClusterID, Node: selected, Namespace: namespace, SampleId: sample,
			})
			if readErr != nil {
				return readErr
			}
			if len(pods.GetConsumers()) == 0 {
				return fmt.Errorf("no pods in namespace %s", namespace)
			}
			for _, pod := range pods.GetConsumers() {
				namedPod := pod.GetName() != "" && !strings.Contains(pod.GetName(), "/")
				if pod.GetKind() != "pod" || !namedPod {
					return fmt.Errorf("namespace %s returned a non-pod consumer: %v", namespace, pod)
				}
			}
		}
	}
	return nil
}

func readEffectiveResourceReservations(t *testing.T, w *platform.Workspace, resource, node string) (int64, int64) {
	t.Helper()
	var actual corev1.Node
	p.MustGet(t, &actual, "node", node)
	var reservedCPU, reservedMemory int64
	platform.Eventually(
		t,
		3*time.Minute,
		"effective reservations served by the real allocation APIs",
		func(ctx context.Context) error {
			nodes, err := p.Admin.ClusterAdmin.ListClusterNodes(ctx, &clusterv1.ListClusterNodesRequest{
				ClusterId: p.ClusterID, Query: node,
			})
			if err != nil {
				return err
			}
			if nodes.GetSample().GetId() == "" || len(nodes.GetNodes()) != 1 {
				return fmt.Errorf("node collection not available: %v", nodes)
			}
			capacity := nodes.GetNodes()[0]
			if capacity.GetCpuMillicoresAllocatable() != actual.Status.Allocatable.Cpu().MilliValue() ||
				capacity.GetMemoryBytesAllocatable() != actual.Status.Allocatable.Memory().Value() {
				return fmt.Errorf("native allocatable capacity differs from Kubernetes: %v", capacity)
			}
			inspector, err := p.Admin.ClusterAdmin.GetNodeAllocations(ctx, &clusterv1.GetNodeAllocationsRequest{
				ClusterId: p.ClusterID, Node: node, WorkspaceId: w.ID, SampleId: nodes.GetSample().GetId(),
			})
			if err != nil {
				return err
			}
			found := false
			for _, consumer := range inspector.GetConsumers() {
				if consumer.GetId() == resource && consumer.GetCpuMillicores() >= serviceCPU+initCPU {
					found = consumer.GetResourceLinkAvailable()
				}
			}
			if !found {
				return fmt.Errorf("resource missing from selected-node inspector: %v", inspector)
			}
			// kindnet runs in kube-system on every kind node with CPU requests.
			if err = nodeHasNamespaces(ctx, w, node, nodes.GetSample().GetId()); err != nil {
				return err
			}
			rows, err := p.User.Resource.ListResourceAllocations(ctx, &resourcev1.ListResourceAllocationsRequest{
				WorkspaceId: w.ID, EnvironmentId: w.EnvironmentID, ResourceIds: []string{resource},
			})
			if err != nil {
				return err
			}
			if len(rows.GetResources()) != 1 {
				return fmt.Errorf("resource reservations unavailable: %v", rows)
			}
			row := rows.GetResources()[0]
			if row.GetCpuMillicores() < serviceCPU+initCPU ||
				row.GetMemoryBytes() < (serviceMemoryMi+initMemoryMi)<<20 {
				return fmt.Errorf("effective init request missing from resource API: %v", row)
			}
			reservedCPU, reservedMemory = row.GetCpuMillicores(), row.GetMemoryBytes()
			return nil
		},
	)
	return reservedCPU, reservedMemory
}

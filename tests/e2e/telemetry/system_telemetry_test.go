package telemetry

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"google.golang.org/protobuf/types/known/timestamppb"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	userv1 "github.com/team-loco/loco/gen/go/loco/user/v1"
	"github.com/team-loco/loco/internal/capacitymetrics"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/rpc"
	"github.com/team-loco/loco/internal/systemtenant"
	"github.com/team-loco/loco/k8sapi/v1alpha1"
	"github.com/team-loco/loco/tests/e2e/platform"
)

const systemReaderEmail = "system-reader@test.local"

// TestAPITelemetryReachesTheSystemTenant checks that the host API's own traces and metrics,
// exported with the system ingest token, land under the system tenant stamped as the control plane.
func TestAPITelemetryReachesTheSystemTenant(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"otel_traces", "otel_metrics_sum"} {
		waitCount(t, "the API's own rows in "+table, fmt.Sprintf(
			"SELECT count() FROM %s WHERE WorkspaceId = '%s' AND ServiceName = 'loco-api' "+
				"AND ResourceAttributes['loco.cluster.id'] = '%s' AND OrganizationId = '' "+
				"AND ResourceAttributes['loco.region'] = '%s'",
			table, systemtenant.WorkspaceID, systemtenant.ControlPlaneClusterID, p.Region,
		), func(count int) bool { return count > 0 })
	}
}

// TestControllerTelemetryReachesTheSystemTenant checks that the controller's metrics, sent through the
// cluster collector's platform pipeline with the cluster's ingest token, land under the system tenant
// stamped with that cluster.
func TestControllerTelemetryReachesTheSystemTenant(t *testing.T) {
	t.Parallel()
	waitCount(t, "the controller's reconcile metrics", fmt.Sprintf(
		"SELECT count() FROM otel_metrics_sum WHERE WorkspaceId = '%s' AND ServiceName = 'loco-controller' "+
			"AND MetricName = 'controller_runtime_reconcile_total' AND ResourceAttributes['loco.cluster.id'] = '%s' "+
			"AND ResourceAttributes['loco.telemetry.scope'] = 'platform'",
		systemtenant.WorkspaceID, p.ClusterID,
	), func(count int) bool { return count > 0 })
}

// TestAgentMetricsReachTheSystemTenant checks that the agent's own metrics, sent through the cluster
// collector's platform pipeline, read back split by cluster and show its sync stream connected.
func TestAgentMetricsReachTheSystemTenant(t *testing.T) {
	t.Parallel()
	platform.Eventually(t, telemetryTimeout, "the agent's stream-connected metric", func(ctx context.Context) error {
		now := time.Now()
		response, err := p.Admin.ObservabilityAdmin.QueryMetrics(ctx, &adminv1.QueryMetricsRequest{
			Params: &observabilityv1.QueryMetricsParams{
				MetricName:      "loco.agent.sync.connected",
				Aggregation:     maxAggregation,
				IntervalSeconds: 60,
				StartTime:       timestamppb.New(now.Add(-10 * time.Minute)),
				EndTime:         timestamppb.New(now),
				Attributes:      map[string]string{"component": "loco-agent"},
			},
			GroupBy: observabilityv1.MetricGroup_METRIC_GROUP_CLUSTER,
		})
		if err != nil {
			return err
		}
		for _, series := range response.GetSeries() {
			if series.GetLabels()["loco.cluster.id"] != p.ClusterID {
				continue
			}
			for _, point := range series.GetPoints() {
				if point.GetValue() == 1 {
					return nil
				}
			}
		}
		return fmt.Errorf("no connected sample for cluster %s in %v", p.ClusterID, response.GetSeries())
	})
}

// TestSystemReaderReadsTheControllersLogs checks that a user with the system read role reads the controller's own
// log lines from the system tenant through the observability API's installation scope, that the system
// tenant's ID is not a workspace, and that a user without the role is denied.
func TestSystemReaderReadsTheControllersLogs(t *testing.T) {
	t.Parallel()
	web := p.Clients(p.ProviderToken(t, systemReaderEmail))
	code, err := platform.ApproveCLILogin(t.Context(), web)
	if err != nil {
		t.Fatal(err)
	}
	exchanged, err := p.Clients("").Auth.ExchangeCLICode(t.Context(), code)
	if err != nil {
		t.Fatal(err)
	}
	reader := p.Clients(exchanged.GetTokens().GetAccessToken())
	me, err := reader.User.WhoAmI(t.Context(), &userv1.WhoAmIRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Admin.SystemRole.GrantSystemRole(t.Context(), &adminv1.GrantSystemRoleRequest{
		UserId: me.GetUser().GetId(), Role: adminv1.SystemRole_SYSTEM_ROLE_READ,
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, revokeErr := p.Admin.SystemRole.RevokeSystemRole(context.Background(), &adminv1.RevokeSystemRoleRequest{
			UserId: me.GetUser().GetId(),
		}); revokeErr != nil {
			t.Errorf("revoke system read: %v", revokeErr)
		}
	})

	query := func(clients *rpc.Clients) (*observabilityv1.QueryLogsResponse, error) {
		return clients.ObservabilityAdmin.QueryLogs(t.Context(), &adminv1.QueryLogsRequest{
			Params: &observabilityv1.QueryLogsParams{
				StartTime: timestamppb.New(time.Now().Add(-time.Hour)),
				EndTime:   timestamppb.Now(),
				Query:     "@component:loco-controller @cluster:" + p.ClusterID,
				PageSize:  1,
			},
		})
	}
	platform.Eventually(
		t,
		telemetryTimeout,
		"a controller log line read as a system reader",
		func(context.Context) error {
			response, queryErr := query(reader)
			if queryErr != nil {
				return queryErr
			}
			if len(response.GetEntries()) == 0 {
				return errors.New("no controller log lines yet")
			}
			return nil
		},
	)
	_, err = reader.Observability.QueryLogs(t.Context(), &observabilityv1.QueryLogsRequest{
		Scope: &observabilityv1.Scope{WorkspaceId: systemtenant.WorkspaceID},
		Params: &observabilityv1.QueryLogsParams{
			StartTime: timestamppb.New(time.Now().Add(-time.Hour)),
			EndTime:   timestamppb.Now(),
		},
	})
	if code := connect.CodeOf(err); code != connect.CodePermissionDenied {
		t.Fatalf("system tenant ID as a workspace: code %v (%v), want permission_denied", code, err)
	}
	_, err = query(p.User)
	if code := connect.CodeOf(err); code != connect.CodePermissionDenied {
		t.Fatalf("system scope without the role: code %v (%v), want permission_denied", code, err)
	}
}

// TestProxyTelemetryReachesTheSystemTenant exercises the proxy's real HTTP ingestion and
// configured exporter, then reads its span back from ClickHouse under the system tenant.
func TestProxyTelemetryReachesTheSystemTenant(t *testing.T) {
	t.Parallel()
	var token string
	platform.Eventually(t, ingestTokenTimeout, "the cluster ingest token", func(ctx context.Context) error {
		var err error
		token, err = p.IngestToken(ctx, p.CollectorNamespace())
		if err == nil && token == "" {
			return errors.New("empty ingest token")
		}
		return err
	})
	status, rejected := postLogs(t, t.Context(), "", "", "proxy platform telemetry e2e", "Bearer "+token)
	if status != http.StatusOK || rejected != 0 {
		t.Fatalf("cluster log ingestion: status %d, rejected %d", status, rejected)
	}
	waitCount(t, "the proxy's own ingestion span", fmt.Sprintf(
		"SELECT count() FROM otel_traces WHERE WorkspaceId = '%s' AND ServiceName = 'loco-obs-proxy' "+
			"AND SpanName = 'ingest.logs' AND ResourceAttributes['loco.cluster.id'] = '%s' AND OrganizationId = ''",
		systemtenant.WorkspaceID, systemtenant.ControlPlaneClusterID), func(count int) bool { return count > 0 })
}

func TestSystemMetricsSelectNodeResourceIdentity(t *testing.T) {
	t.Parallel()
	var token string
	platform.Eventually(t, ingestTokenTimeout, "the cluster ingest token", func(ctx context.Context) error {
		var err error
		token, err = p.IngestToken(ctx, p.CollectorNamespace())
		if err == nil && token == "" {
			return errors.New("empty ingest token")
		}
		return err
	})
	const name = "e2e.node.identity"
	timestamp := time.Now().Truncate(time.Second)
	metrics := pmetric.NewMetrics()
	samples := []struct {
		node  string
		value float64
	}{{"e2e-node-a", 0.2}, {"e2e-node-b", 0.8}}
	for _, sample := range samples {
		resource := metrics.ResourceMetrics().AppendEmpty()
		resource.Resource().Attributes().PutStr("loco.telemetry.scope", "platform")
		resource.Resource().Attributes().PutStr("k8s.node.name", sample.node)
		metric := resource.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
		metric.SetName(name)
		point := metric.SetEmptyGauge().DataPoints().AppendEmpty()
		point.SetTimestamp(pcommon.NewTimestampFromTime(timestamp))
		point.SetDoubleValue(sample.value)
		// A point label must not override the node identity from its resource.
		point.Attributes().PutStr("node", "e2e-node-decoy")
	}
	payload, err := pmetricotlp.NewExportRequestFromMetrics(metrics).MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	response := do(t, t.Context(), http.MethodPost, p.OTLPURL+"/v1/metrics", map[string]string{
		contentType: protobufContentType, authorizationHeader: "Bearer " + token,
	}, payload)
	if response.status != http.StatusOK {
		t.Fatalf("metric ingestion status %d: %s", response.status, response.body)
	}
	decoded := pmetricotlp.NewExportResponse()
	if err = decoded.UnmarshalProto(response.body); err != nil {
		t.Fatal(err)
	}
	if rejected := decoded.PartialSuccess().RejectedDataPoints(); rejected != 0 {
		t.Fatalf("rejected %d metric points", rejected)
	}
	query := func(node string) (*observabilityv1.QueryMetricsResponse, error) {
		return p.Admin.ObservabilityAdmin.QueryMetrics(t.Context(), &adminv1.QueryMetricsRequest{
			Params: &observabilityv1.QueryMetricsParams{
				MetricName:      name,
				Aggregation:     "avg",
				IntervalSeconds: 60,
				StartTime:       timestamppb.New(timestamp.Add(-time.Minute)),
				EndTime:         timestamppb.New(timestamp.Add(time.Minute)),
				Attributes:      map[string]string{"cluster": p.ClusterID, "node": node},
			},
		})
	}
	platform.Eventually(
		t,
		telemetryTimeout,
		"node-specific metrics through OTLP and ClickHouse",
		func(context.Context) error {
			for _, sample := range samples {
				result, queryErr := query(sample.node)
				if queryErr != nil {
					return queryErr
				}
				if len(result.GetSeries()) != 1 || len(result.GetSeries()[0].GetPoints()) != 1 {
					return fmt.Errorf("node %s: want one point, got %v", sample.node, result)
				}
				if value := result.GetSeries()[0].GetPoints()[0].GetValue(); math.Abs(value-sample.value) > 1e-9 {
					return fmt.Errorf("node %s: value %g, want %g", sample.node, value, sample.value)
				}
			}
			return nil
		},
	)
	result, err := query("e2e-node-decoy")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.GetSeries()) != 0 {
		t.Fatalf("point label selected unrelated node data: %v", result)
	}
}

// TestControllerLogsLinkToTheirReconcile follows a real deployment's diagnostic through
// controller stdout, node file collection, ingest and the installation-scoped read API.
func TestControllerLogsLinkToTheirReconcile(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const name = "controller-logs"
	dir := t.TempDir()
	platform.WriteLocoFile(t, dir, locofile.File{
		Partial:  name,
		Services: map[string]locofile.Service{name: platform.ImageService(p.AlternatePortImage, w.Host(name))},
	})
	start := time.Now()
	w.MustLoco(t, dir, "deploy", "--yes")
	resourceID := w.ResourceID(t, name)
	platform.Eventually(
		t,
		telemetryTimeout,
		"a controller diagnostic linked to this deployment's reconcile",
		func(ctx context.Context) error {
			logs, err := p.Admin.ObservabilityAdmin.QueryLogs(ctx, &adminv1.QueryLogsRequest{
				Params: &observabilityv1.QueryLogsParams{
					StartTime: timestamppb.New(start),
					EndTime:   timestamppb.Now(),
					Query:     "@component:loco-controller @cluster:" + p.ClusterID,
					PageSize:  1000,
				},
			})
			if err != nil {
				return err
			}
			for _, entry := range logs.GetEntries() {
				if entry.GetLogAttributes()["resource"] != resourceID {
					continue
				}
				if entry.GetLogAttributes()["reason"] != string(v1alpha1.ProblemHealthCheckFailing) {
					continue
				}
				if entry.GetLogAttributes()["detail"] != "Health check GET :8080/ failed: connection refused" {
					continue
				}
				if entry.GetResourceAttributes()["loco.cluster.id"] != p.ClusterID {
					return errors.New("diagnostic lost its cluster identity")
				}
				if entry.GetLogAttributes()["log.file.path"] == "" ||
					entry.GetResourceAttributes()["k8s.node.name"] == "" {
					return errors.New("controller diagnostic did not come from node file collection")
				}
				if entry.GetTraceId() == "" || entry.GetSpanId() == "" {
					return errors.New("controller diagnostic has no trace/span IDs")
				}
				trace, err := p.Admin.ObservabilityAdmin.GetTrace(ctx, &adminv1.GetTraceRequest{
					Params: &observabilityv1.GetTraceParams{
						TraceId: entry.GetTraceId(),
					},
				})
				if err != nil {
					return err
				}
				for _, span := range trace.GetSpans() {
					if span.GetSpanId() == entry.GetSpanId() && span.GetName() == "placement.status" {
						if err := installationTraceColumns(ctx, entry.GetTraceId(), start); err != nil {
							return err
						}
						t.Logf(
							"controller diagnostic read through API: body=%q reason=%s detail=%q trace=%s span=%s resource=%s cluster=%s",
							entry.GetBody(),
							entry.GetLogAttributes()["reason"],
							entry.GetLogAttributes()["detail"],
							entry.GetTraceId(),
							entry.GetSpanId(),
							resourceID,
							entry.GetResourceAttributes()["loco.cluster.id"],
						)
						return nil
					}
				}
				return fmt.Errorf(
					"controller diagnostic trace %s has no placement.status span %s yet",
					entry.GetTraceId(),
					entry.GetSpanId(),
				)
			}
			return errors.New("no correlated controller diagnostic for this deployment yet")
		},
	)
}

// TestSystemMetricsGroupByClusterAndPod ingests one metric from the worker cluster and the control
// plane, then reads it split by cluster and by pod, keeping the top groups and folding the rest.
func TestSystemMetricsGroupByClusterAndPod(t *testing.T) {
	t.Parallel()
	var token string
	platform.Eventually(t, ingestTokenTimeout, "the cluster ingest token", func(ctx context.Context) error {
		var err error
		token, err = p.IngestToken(ctx, p.CollectorNamespace())
		if err == nil && token == "" {
			return errors.New("empty ingest token")
		}
		return err
	})
	const (
		name = "e2e.group.depth"
		rest = "rest"
	)
	timestamp := time.Now().Truncate(time.Second)
	export := func(bearer string, pods map[string]float64) {
		metrics := pmetric.NewMetrics()
		for pod, value := range pods {
			resource := metrics.ResourceMetrics().AppendEmpty()
			resource.Resource().Attributes().PutStr("loco.telemetry.scope", "platform")
			resource.Resource().Attributes().PutStr("k8s.pod.name", pod)
			metric := resource.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
			metric.SetName(name)
			point := metric.SetEmptyGauge().DataPoints().AppendEmpty()
			point.SetTimestamp(pcommon.NewTimestampFromTime(timestamp))
			point.SetDoubleValue(value)
		}
		payload, err := pmetricotlp.NewExportRequestFromMetrics(metrics).MarshalProto()
		if err != nil {
			t.Fatal(err)
		}
		response := do(t, t.Context(), http.MethodPost, p.OTLPURL+"/v1/metrics", map[string]string{
			contentType: protobufContentType, authorizationHeader: "Bearer " + bearer,
		}, payload)
		if response.status != http.StatusOK {
			t.Fatalf("metric ingestion status %d: %s", response.status, response.body)
		}
	}
	export(token, map[string]float64{"e2e-group-a": 1, "e2e-group-b": 5})
	export(platform.SystemIngestToken, map[string]float64{"e2e-group-api": 3})

	query := func(ctx context.Context, group observabilityv1.MetricGroup, top int32) (map[string]float64, error) {
		response, err := p.Admin.ObservabilityAdmin.QueryMetrics(ctx, &adminv1.QueryMetricsRequest{
			Params: &observabilityv1.QueryMetricsParams{
				MetricName:      name,
				Aggregation:     maxAggregation,
				IntervalSeconds: 600,
				StartTime:       timestamppb.New(timestamp.Add(-time.Minute)),
				EndTime:         timestamppb.New(timestamp.Add(time.Minute)),
			},
			GroupBy:   group,
			TopGroups: top,
		})
		if err != nil {
			return nil, err
		}
		values := map[string]float64{}
		for _, series := range response.GetSeries() {
			key := rest
			if !series.GetRest() {
				key = series.GetLabels()["loco.cluster.id"] + "/" + series.GetLabels()["k8s.pod.name"]
			}
			for _, point := range series.GetPoints() {
				values[key] = math.Max(values[key], point.GetValue())
			}
		}
		return values, nil
	}
	cases := []struct {
		group observabilityv1.MetricGroup
		top   int32
		want  map[string]float64
	}{
		{observabilityv1.MetricGroup_METRIC_GROUP_CLUSTER, 1, map[string]float64{p.ClusterID + "/": 5, rest: 3}},
		{observabilityv1.MetricGroup_METRIC_GROUP_POD, 2, map[string]float64{
			p.ClusterID + "/e2e-group-b":                          5,
			systemtenant.ControlPlaneClusterID + "/e2e-group-api": 3,
			rest: 1,
		}},
	}
	platform.Eventually(t, telemetryTimeout, "metrics grouped by cluster and pod", func(ctx context.Context) error {
		for _, c := range cases {
			got, err := query(ctx, c.group, c.top)
			if err != nil {
				return err
			}
			if !maps.Equal(got, c.want) {
				return fmt.Errorf("%v top %d = %v, want %v", c.group, c.top, got, c.want)
			}
		}
		return nil
	})
}

// TestCollectorsReportTheirOwnMetrics checks that each of the cluster's collectors sends its queue metrics through
// its platform pipeline, landing under the system tenant stamped with that cluster.
func TestCollectorsReportTheirOwnMetrics(t *testing.T) {
	t.Parallel()
	waitCount(t, "the node, workload and cluster collectors' queue sizes", fmt.Sprintf(
		"SELECT uniqExact(ServiceName) FROM otel_metrics_gauge WHERE WorkspaceId = '%s' "+
			"AND MetricName = 'otelcol_exporter_queue_size' AND ResourceAttributes['loco.cluster.id'] = '%s' "+
			"AND ServiceName IN ('node-collector', 'workload-collector', 'cluster-collector')",
		systemtenant.WorkspaceID, p.ClusterID,
	), func(count int) bool { return count == 3 })
}

// TestCollectorFreshnessCountsTheClustersCollectors checks that the cluster's collectors report and every node its
// agent lists has a node collector.
func TestCollectorFreshnessCountsTheClustersCollectors(t *testing.T) {
	t.Parallel()
	platform.Eventually(t, telemetryTimeout, "the cluster's collectors to report", func(ctx context.Context) error {
		nodes, err := p.Admin.ClusterAdmin.ListClusterNodes(ctx, &clusterv1.ListClusterNodesRequest{
			ClusterId: p.ClusterID,
		})
		if err != nil {
			return err
		}
		if nodes.GetTotalCount() == 0 {
			return errors.New("the agent lists no nodes")
		}
		response, err := p.Admin.ClusterAdmin.ListCollectorFreshness(ctx, &clusterv1.ListCollectorFreshnessRequest{})
		if err != nil {
			return err
		}
		var cluster *clusterv1.CollectorFreshness
		for _, c := range response.GetClusters() {
			if c.GetClusterId() == p.ClusterID {
				cluster = c
			}
		}
		if cluster == nil {
			return fmt.Errorf("no collector freshness for cluster %s in %v", p.ClusterID, response)
		}
		if cluster.GetCollectorsReporting() == 0 {
			return fmt.Errorf("no collectors reporting: %v", cluster)
		}
		if cluster.GetMissingNodeCount() != 0 {
			return fmt.Errorf("nodes missing a node collector: %v", cluster)
		}
		return nil
	})
}

// TestProxyMetricsNameTheSendingCluster checks that the proxy's own ingest metrics name the cluster that sent the
// records on each data point, while their resource names the proxy's control plane.
func TestProxyMetricsNameTheSendingCluster(t *testing.T) {
	t.Parallel()
	waitCount(t, "the proxy's ingested records for this cluster", fmt.Sprintf(
		"SELECT count() FROM otel_metrics_sum WHERE WorkspaceId = '%s' AND ServiceName = 'loco-obs-proxy' "+
			"AND MetricName = 'loco.ingest.records' AND ClusterId = '%s' "+
			"AND ResourceAttributes['loco.cluster.id'] = '%s'",
		systemtenant.WorkspaceID, p.ClusterID, systemtenant.ControlPlaneClusterID,
	), func(count int) bool { return count > 0 })
}

// TestWorkerKubernetesMetricsAreStoredOnce checks that node metrics the platform pipeline stores under the system
// tenant are not also stored as rows of no workspace.
func TestWorkerKubernetesMetricsAreStoredOnce(t *testing.T) {
	t.Parallel()
	for _, metric := range []string{"k8s.node.cpu.usage", "k8s.node.allocatable_cpu"} {
		filter := fmt.Sprintf("MetricName = '%s' AND ResourceAttributes['loco.cluster.id'] = '%s'", metric, p.ClusterID)
		waitCount(t, metric+" under the system tenant", fmt.Sprintf(
			"SELECT count() FROM otel_metrics_gauge WHERE WorkspaceId = '%s' AND %s", systemtenant.WorkspaceID, filter,
		), func(count int) bool { return count > 0 })
		count, err := p.ClickHouseCount(t.Context(), fmt.Sprintf(
			"SELECT count() FROM otel_metrics_gauge WHERE WorkspaceId = '' AND %s", filter,
		))
		if err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("%s: %d rows of no workspace, want none", metric, count)
		}
	}
}

// TestDataStoreHealthReachesTheSystemTenant checks that the API's store samples reach the system tenant as the
// control plane's, under no pod.
func TestDataStoreHealthReachesTheSystemTenant(t *testing.T) {
	t.Parallel()
	waitCount(t, "the API's PostgreSQL and ClickHouse samples", fmt.Sprintf(
		"SELECT uniqExact(MetricName) FROM otel_metrics_gauge WHERE WorkspaceId = '%s' AND ServiceName = 'loco-api' "+
			"AND MetricName IN ('loco.postgres.connections', 'loco.clickhouse.disk.free') AND Value > 0 "+
			"AND ResourceAttributes['loco.cluster.id'] = '%s' AND ResourceAttributes['k8s.pod.name'] = ''",
		systemtenant.WorkspaceID, systemtenant.ControlPlaneClusterID,
	), func(count int) bool { return count == 2 })
}

// TestControlPlaneNodesListFromItsOwnTelemetry sends node metrics as the control plane's collectors do, with the
// system ingest token, and lists them through ListClusterNodes for the control plane.
func TestControlPlaneNodesListFromItsOwnTelemetry(t *testing.T) {
	t.Parallel()
	node := "e2e-control-plane-node-" + platform.RandomHex(4)
	metrics := pmetric.NewMetrics()
	resource := metrics.ResourceMetrics().AppendEmpty()
	resource.Resource().Attributes().PutStr("loco.telemetry.scope", "platform")
	resource.Resource().Attributes().PutStr("k8s.node.name", node)
	resource.Resource().Attributes().PutStr(capacitymetrics.Interval, "60s")
	gauges := resource.ScopeMetrics().AppendEmpty().Metrics()
	for name, value := range map[string]float64{"k8s.node.condition_ready": 1, "k8s.node.allocatable_cpu": 2} {
		metric := gauges.AppendEmpty()
		metric.SetName(name)
		point := metric.SetEmptyGauge().DataPoints().AppendEmpty()
		point.SetTimestamp(pcommon.NewTimestampFromTime(time.Now()))
		point.SetDoubleValue(value)
	}
	payload, err := pmetricotlp.NewExportRequestFromMetrics(metrics).MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	response := do(t, t.Context(), http.MethodPost, p.OTLPURL+"/v1/metrics", map[string]string{
		contentType: protobufContentType, authorizationHeader: "Bearer " + platform.SystemIngestToken,
	}, payload)
	if response.status != http.StatusOK {
		t.Fatalf("metric ingestion status %d: %s", response.status, response.body)
	}
	platform.Eventually(t, telemetryTimeout, "the control plane's node listed", func(ctx context.Context) error {
		listed, err := p.Admin.ClusterAdmin.ListClusterNodes(ctx, &clusterv1.ListClusterNodesRequest{
			ClusterId: systemtenant.ControlPlaneClusterID, Query: node,
		})
		if err != nil {
			return err
		}
		nodes := listed.GetNodes()
		if len(nodes) != 1 || !nodes[0].GetReady() || nodes[0].GetCpuMillicoresAllocatable() != 2000 {
			return fmt.Errorf("control-plane nodes matching %s = %v, want one ready node with 2 CPUs", node, nodes)
		}
		return nil
	})
}

// installationTraceColumns reads the root service.name of trace id through the installation
// service's attribute columns.
func installationTraceColumns(ctx context.Context, id string, start time.Time) error {
	listed, err := p.Admin.ObservabilityAdmin.ListTraces(ctx, &adminv1.ListTracesRequest{
		Params: &observabilityv1.ListTracesParams{
			StartTime:            timestamppb.New(start),
			EndTime:              timestamppb.Now(),
			TraceIds:             []string{id},
			AttributeKeys:        []string{"service.name"},
			IncludeAttributeKeys: true,
		},
	})
	if err != nil {
		return err
	}
	if len(listed.GetSummaries()) != 1 || listed.GetSummaries()[0].GetTraceId() != id {
		return fmt.Errorf("installation trace columns for %s: %v", id, listed.GetSummaries())
	}
	summary := listed.GetSummaries()[0]
	if summary.GetAttributes()["service.name"] == "" ||
		!slices.Contains(summary.GetAvailableAttributeKeys(), "service.name") {
		return fmt.Errorf("installation trace %s has no root service.name column: %v", id, summary)
	}
	return nil
}

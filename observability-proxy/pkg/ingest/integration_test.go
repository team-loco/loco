package ingest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.uber.org/zap/zaptest"
	"go.yaml.in/yaml/v3"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/timestamppb"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/internal/bearer"
	chClient "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/clickhouse/clickhousetest"
	"github.com/team-loco/loco/internal/clickhouse/migrations"
	"github.com/team-loco/loco/internal/ingesttoken/ingesttest"
	"github.com/team-loco/loco/internal/logquery"
	"github.com/team-loco/loco/internal/systemtenant"
)

const (
	testTTL              = 24 * time.Hour
	testIngestTimeout    = time.Minute // a first insert into new tables under load outlasts the production default
	testDialTimeout      = 10 * time.Second
	testFlushInterval    = 10 * time.Millisecond
	testBatchItems       = 8192
	testMaxQueuedBytes   = 32 << 20
	testInsertWorkers    = 2
	testQueryTimeout     = 10 * time.Second
	testQueryLimit       = int32(10)
	testMaxConns         = 2
	testIntervalSeconds  = int32(60)
	testWindow           = 10 * time.Minute
	testWorkspaceID      = "11111111-2222-3333-4444-555555555555"
	testEnvironmentID    = "66666666-7777-8888-9999-000000000000"
	testResourceID       = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	testOrganizationID   = "99999999-8888-7777-6666-555555555555"
	testRegion           = "us-ca-1"
	testServiceName      = "web"
	testEventName        = "deploy.started"
	testIngestedLogBody  = "ingested over otlp http"
	testSpanName         = "GET /"
	testMetricName       = "http.server.active_requests"
	testMetricValue      = 7.5
	testSpanDuration     = 1500 * time.Microsecond
	chartValues          = "../../../charts/loco-control-plane/values.yaml"
	avgAggregation       = "avg"
	sumAggregation       = "sum"
	regionAttribute      = "loco.region"
	serviceNameAttribute = "service.name"
)

var (
	testTraceID = pcommon.TraceID{
		0x0a,
		0xf7,
		0x65,
		0x19,
		0x16,
		0xcd,
		0x43,
		0xdd,
		0x84,
		0x48,
		0xeb,
		0x21,
		0x1c,
		0x80,
		0x31,
		0x9c,
	}
	testSpanID = pcommon.SpanID{0xb7, 0xad, 0x6b, 0x71, 0x69, 0x20, 0x33, 0x31}
)

type ingestFixture struct {
	admin     driver.Conn
	adminDSN  string
	ingestDSN string
	database  string
}

func newIngestFixture(t *testing.T) *ingestFixture {
	t.Helper()
	db := clickhousetest.New(t, "loco_obs_ingest_test_")
	ingestDSN := db.GrantedUser(t, chartIngestGrants(t, db.Name)...)
	return &ingestFixture{admin: db.Admin, adminDSN: db.DSN, ingestDSN: ingestDSN, database: db.Name}
}

// chartIngestGrants returns the grants the loco-control-plane chart gives its ingest user, the
// user whose first grant is an INSERT, moved to database.
func chartIngestGrants(t *testing.T, database string) []string {
	t.Helper()
	data, err := os.ReadFile(chartValues)
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		ClickHouse struct {
			ClickHouse struct {
				Database string `yaml:"database"`
				Users    []struct {
					Grants []string `yaml:"grants"`
				} `yaml:"users"`
			} `yaml:"clickhouse"`
		} `yaml:"clickhouse"`
	}
	if err = yaml.Unmarshal(data, &values); err != nil {
		t.Fatal(err)
	}
	chart := values.ClickHouse.ClickHouse
	for _, user := range chart.Users {
		if len(user.Grants) == 0 || !strings.HasPrefix(user.Grants[0], "GRANT INSERT") {
			continue
		}
		grants := make([]string, len(user.Grants))
		for i, grant := range user.Grants {
			grants[i] = strings.Replace(grant, " ON "+chart.Database+".", " ON "+database+".", 1)
		}
		return grants
	}
	t.Fatalf("%s has no ingest user", chartValues)
	return nil
}

func (f *ingestFixture) migrate(t *testing.T) {
	t.Helper()
	cfg := migrations.Config{
		DSN: f.adminDSN, Database: f.database,
	}
	if err := migrations.Up(t.Context(), cfg); err != nil {
		t.Fatalf("migrate: %v", err)
	}
}

func (f *ingestFixture) writer(t *testing.T) *Writer {
	t.Helper()
	cfg := Config{
		DSN:         f.ingestDSN,
		Database:    f.database,
		Timeout:     testIngestTimeout,
		DialTimeout: testDialTimeout,
		Version:     "test",

		FlushInterval:  testFlushInterval,
		BatchItems:     testBatchItems,
		MaxQueuedBytes: testMaxQueuedBytes,
		InsertWorkers:  testInsertWorkers,
	}
	writer, err := NewWriter(t.Context(), cfg, zaptest.NewLogger(t), metricnoop.NewMeterProvider())
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	return writer
}

func (f *ingestFixture) ingestConn(t *testing.T) driver.Conn {
	t.Helper()
	client, err := chClient.NewClient(f.ingestDSN, f.database, testMaxConns, testQueryTimeout)
	if err != nil {
		t.Fatalf("open ingest connection: %v", err)
	}
	t.Cleanup(client.Close)
	return client.Conn()
}

func tenantResource(resource pcommon.Resource) {
	attrs := resource.Attributes()
	attrs.PutStr(serviceNameAttribute, testServiceName)
	attrs.PutStr("loco.organization.id", testOrganizationID)
	attrs.PutStr("loco.workspace.id", testWorkspaceID)
	attrs.PutStr("loco.environment.id", testEnvironmentID)
	attrs.PutStr("loco.resource.id", testResourceID)
	attrs.PutStr(regionAttribute, testRegion)
	attrs.PutStr(retentionAttribute, "30")
}

func testLogs(now time.Time) plog.Logs {
	logs := plog.NewLogs()
	resourceLogs := logs.ResourceLogs().AppendEmpty()
	tenantResource(resourceLogs.Resource())
	record := resourceLogs.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	record.SetTimestamp(pcommon.NewTimestampFromTime(now))
	record.SetSeverityText("INFO")
	record.SetSeverityNumber(plog.SeverityNumberInfo)
	record.SetEventName(testEventName)
	record.SetTraceID(testTraceID)
	record.SetSpanID(testSpanID)
	record.Body().SetStr(testIngestedLogBody)
	return logs
}

func testTraces(now time.Time) ptrace.Traces {
	traces := ptrace.NewTraces()
	resourceSpans := traces.ResourceSpans().AppendEmpty()
	tenantResource(resourceSpans.Resource())
	span := resourceSpans.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.SetName(testSpanName)
	span.SetTraceID(testTraceID)
	span.SetSpanID(testSpanID)
	span.SetKind(ptrace.SpanKindServer)
	span.SetStartTimestamp(pcommon.NewTimestampFromTime(now))
	span.SetEndTimestamp(pcommon.NewTimestampFromTime(now.Add(testSpanDuration)))
	return traces
}

func testMetrics(now time.Time) pmetric.Metrics {
	metrics := pmetric.NewMetrics()
	resourceMetrics := metrics.ResourceMetrics().AppendEmpty()
	tenantResource(resourceMetrics.Resource())
	metric := resourceMetrics.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	metric.SetName(testMetricName)
	point := metric.SetEmptyGauge().DataPoints().AppendEmpty()
	point.SetTimestamp(pcommon.NewTimestampFromTime(now))
	point.SetDoubleValue(testMetricValue)
	return metrics
}

func postOTLP(t *testing.T, endpoint, authorization string, body []byte) []byte {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	request.Header.Set("Content-Type", protobufContentType)
	request.Header.Set(authorizationHeader, authorization)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", endpoint, err)
	}
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if err := response.Body.Close(); err != nil {
		t.Errorf("close body: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("POST %s status = %d", endpoint, response.StatusCode)
	}
	return payload
}

func startServers(t *testing.T, service *Service) (string, ptraceotlp.GRPCClient) {
	t.Helper()
	httpServer := httptest.NewServer(service.Handler())
	t.Cleanup(httpServer.Close)
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	grpcServer := service.GRPCServer()
	go func() {
		if serveErr := grpcServer.Serve(listener); serveErr != nil {
			t.Errorf("serve grpc: %v", serveErr)
		}
	}()
	t.Cleanup(grpcServer.Stop)
	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial grpc: %v", err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close grpc: %v", err)
		}
	})
	return httpServer.URL, ptraceotlp.NewGRPCClient(conn)
}

func (f *ingestFixture) startedWriter(t *testing.T) *Writer {
	t.Helper()
	f.migrate(t)
	writer := f.writer(t)
	ctx, cancel := context.WithTimeout(t.Context(), testIngestTimeout)
	defer cancel()
	if err := CheckSchema(ctx, f.ingestConn(t), f.database, writer.Tables()); err != nil {
		t.Fatalf("CheckSchema: %v", err)
	}
	if err := writer.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		if err := writer.Shutdown(context.Background()); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	})
	return writer
}

const (
	quotedLogMessage = `said "hello"`
	quotedLogText    = `say "hello" from C:\app`
	quotedJSONString = `"hello"`
	quotedJSONObject = `{"msg":"said \"hello\"","user":{"id":"42"}}`
)

func TestLogBodiesRoundTripAndRemainSearchable(t *testing.T) {
	f := newIngestFixture(t)
	writer := f.startedWriter(t)
	cp := newPlacedControlPlane(t)
	service := newGatedService(writer.Consumers(), cp)
	httpURL, _ := startServers(t, service)
	reader := f.reader(t)
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name  string
		body  any
		want  string
		query string
	}{
		{
			name:  "structured",
			body:  map[string]any{"msg": quotedLogMessage, "user": map[string]any{"id": "42"}},
			want:  quotedJSONObject,
			query: `@user.id:42 @msg:"said \"hello\""`,
		},
		{
			name:  "json-line",
			body:  quotedJSONObject,
			want:  quotedJSONObject,
			query: `@user.id:42 @msg:"said \"hello\""`,
		},
		{
			name:  "multiline",
			body:  "{\n  \"msg\": \"paid\",\n  \"user\": {\"id\": \"42\"}\n}",
			want:  "{\n  \"msg\": \"paid\",\n  \"user\": {\"id\": \"42\"}\n}",
			query: `@user.id:42 @msg:paid`,
		},
		{name: "text", body: quotedLogText, want: quotedLogText, query: `"say \"hello\""`},
		{name: "json-string", body: quotedJSONString, want: quotedJSONString, query: `hello`},
		{
			name:  "malformed-object",
			body:  `{"user":{"id":"42"}}}`,
			want:  `{"user":{"id":"42"}}}`,
			query: `-@user.id:42`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := testLogs(now)
			record := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
			if err := record.Body().FromRaw(tc.body); err != nil {
				t.Fatal(err)
			}
			record.Attributes().PutStr("case", tc.name)
			payload, err := plogotlp.NewExportRequestFromLogs(logs).MarshalProto()
			if err != nil {
				t.Fatal(err)
			}
			postOTLP(t, httpURL+LogsPath, cp.bearer(), payload)
			filter, err := logquery.Parse("case:" + tc.name + " " + tc.query)
			if err != nil {
				t.Fatal(err)
			}
			result, err := reader.QueryLogs(t.Context(), chClient.LogQuery{
				WorkspaceID: testWorkspaceID, ResourceIDs: []string{testResourceID},
				Start: now.Add(-testWindow), End: now.Add(testWindow), Limit: testQueryLimit,
				Filter: filter, Order: observabilityv1.LogOrder_LOG_ORDER_NEWEST_FIRST,
			})
			if err != nil {
				t.Fatal(err)
			}
			entries := result.GetEntries()
			if len(entries) != 1 {
				t.Fatalf("query %q returned %d entries, want one", tc.query, len(entries))
			}
			if entries[0].GetBody() != tc.want {
				t.Fatalf("body = %q, want %q", entries[0].GetBody(), tc.want)
			}
			t.Logf("query: case:%s %s\nbody: %s\nattributes: %v",
				tc.name, tc.query, entries[0].GetBody(), entries[0].GetLogAttributes())
		})
	}
}

func TestOTLPIngestIsReadableThroughTheQueryPath(t *testing.T) {
	f := newIngestFixture(t)
	writer := f.startedWriter(t)
	cp := newPlacedControlPlane(t)
	service := newGatedService(writer.Consumers(), cp)
	httpURL, tracesClient := startServers(t, service)

	now := time.Now().UTC().Truncate(time.Second)
	logsRequest := plogotlp.NewExportRequestFromLogs(testLogs(now))
	logsBody, err := logsRequest.MarshalProto()
	if err != nil {
		t.Fatalf("marshal logs: %v", err)
	}
	postOTLP(t, httpURL+LogsPath, cp.bearer(), logsBody)
	metricsRequest := pmetricotlp.NewExportRequestFromMetrics(testMetrics(now))
	metricsBody, err := metricsRequest.MarshalProto()
	if err != nil {
		t.Fatalf("marshal metrics: %v", err)
	}
	postOTLP(t, httpURL+MetricsPath, cp.bearer(), metricsBody)
	tracesRequest := ptraceotlp.NewExportRequestFromTraces(testTraces(now))
	tracesCtx := metadata.AppendToOutgoingContext(t.Context(), authorizationMetadata, cp.bearer())
	if _, err = tracesClient.Export(tracesCtx, tracesRequest); err != nil {
		t.Fatalf("export traces over grpc: %v", err)
	}

	reader := f.reader(t)
	start := now.Add(-testWindow)
	end := now.Add(testWindow)
	queried, err := reader.QueryLogs(t.Context(), chClient.LogQuery{
		WorkspaceID: testWorkspaceID,
		ResourceIDs: []string{testResourceID},
		Start:       start,
		End:         end,
		Limit:       testQueryLimit,
		Order:       observabilityv1.LogOrder_LOG_ORDER_NEWEST_FIRST,
	})
	if err != nil {
		t.Fatalf("QueryLogs: %v", err)
	}
	entries := queried.GetEntries()
	if len(entries) != 1 || entries[0].GetBody() != testIngestedLogBody ||
		entries[0].GetResourceId() != testResourceID {
		t.Fatalf("QueryLogs = %v, want the ingested record", entries)
	}

	traces, err := reader.GetTrace(
		t.Context(),
		&observabilityv1.GetTraceRequest{
			Params: &observabilityv1.GetTraceParams{
				TraceId: testTraceID.String(),
			},
			Scope: &observabilityv1.Scope{WorkspaceId: testWorkspaceID},
		},
	)
	if err != nil {
		t.Fatalf("GetTrace: %v", err)
	}
	spans := traces.GetSpans()
	if len(spans) != 1 || spans[0].GetName() != testSpanName || spans[0].GetTraceId() != testTraceID.String() {
		t.Fatalf("GetTrace = %v, want the ingested span", spans)
	}

	series, err := reader.QueryMetrics(
		t.Context(),
		&chClient.MetricsQuery{
			QueryMetricsParams: &observabilityv1.QueryMetricsParams{
				Region:          testRegion,
				StartTime:       timestamppb.New(start),
				EndTime:         timestamppb.New(end),
				MetricName:      testMetricName,
				IntervalSeconds: testIntervalSeconds,
				Aggregation:     avgAggregation,
			},
			WorkspaceID:   testWorkspaceID,
			EnvironmentID: testEnvironmentID,
			ResourceIDs:   []string{testResourceID},
		},
	)
	if err != nil {
		t.Fatalf("QueryMetrics: %v", err)
	}
	if len(series) != 1 || len(series[0].GetPoints()) != 1 || series[0].GetPoints()[0].GetValue() != testMetricValue {
		t.Fatalf("QueryMetrics = %v, want the ingested point", series)
	}

	var eventName, organizationID string
	row := f.admin.QueryRow(t.Context(), "SELECT EventName, OrganizationId FROM "+f.database+".otel_logs")
	if err := row.Scan(&eventName, &organizationID); err != nil {
		t.Fatalf("read log columns: %v", err)
	}
	if eventName != testEventName || organizationID != testOrganizationID {
		t.Fatalf("EventName = %q, OrganizationId = %q", eventName, organizationID)
	}
}

func TestOnlyRecordsOfPlacedWorkspacesReachClickHouse(t *testing.T) {
	f := newIngestFixture(t)
	writer := f.startedWriter(t)
	cp := newPlacedControlPlane(t)
	service := newGatedService(writer.Consumers(), cp)
	httpURL, _ := startServers(t, service)

	now := time.Now().UTC().Truncate(time.Second)
	logs := testLogs(now)
	foreign := logs.ResourceLogs().AppendEmpty()
	testLogs(now).ResourceLogs().At(0).CopyTo(foreign)
	foreign.Resource().Attributes().PutStr(workspaceAttribute, testOtherWorkspaceID)
	body, err := plogotlp.NewExportRequestFromLogs(logs).MarshalProto()
	if err != nil {
		t.Fatalf("marshal logs: %v", err)
	}
	payload := postOTLP(t, httpURL+LogsPath, cp.bearer(), body)
	response := plogotlp.NewExportResponse()
	if decodeErr := response.UnmarshalProto(payload); decodeErr != nil {
		t.Fatalf("decode response: %v", decodeErr)
	}
	if response.PartialSuccess().RejectedLogRecords() != 1 {
		t.Fatalf("partial success = %v, want one rejected record", response.PartialSuccess())
	}

	countQuery := "SELECT WorkspaceId, count() FROM " + f.database + ".otel_logs GROUP BY WorkspaceId"
	rows, err := f.admin.Query(t.Context(), countQuery)
	if err != nil {
		t.Fatalf("count rows: %v", err)
	}
	defer rows.Close()
	stored := map[string]uint64{}
	for rows.Next() {
		var workspaceID string
		var count uint64
		if err := rows.Scan(&workspaceID, &count); err != nil {
			t.Fatalf("scan: %v", err)
		}
		stored[workspaceID] = count
	}
	if len(stored) != 1 || stored[testWorkspaceID] != 1 {
		t.Fatalf("stored rows by workspace = %v, want one row for %s", stored, testWorkspaceID)
	}
}

// deletedWorkspaceBatch exports a deleted workspace's record followed by a newly placed
// workspace's. In this order the deleted workspace's record passes admission against the cached
// snapshot before the new workspace's record refetches it.
type deletedWorkspaceBatch struct {
	path     string
	table    string
	days     uint32
	request  func(now time.Time) interface{ MarshalProto() ([]byte, error) }
	rejected func(payload []byte) (int64, error)
}

func placeOtherWorkspace(resource pcommon.Resource) {
	resource.Attributes().PutStr(workspaceAttribute, testOtherWorkspaceID)
	resource.Attributes().Remove(resourceAttribute)
}

func TestRecordsOfAWorkspaceDeletedBeforeARefetchAreRejected(t *testing.T) {
	batches := []deletedWorkspaceBatch{
		{
			path: LogsPath, table: "otel_logs", days: 30,
			request: func(now time.Time) interface{ MarshalProto() ([]byte, error) } {
				logs := testLogs(now)
				testLogs(now).ResourceLogs().At(0).CopyTo(logs.ResourceLogs().AppendEmpty())
				placeOtherWorkspace(logs.ResourceLogs().At(1).Resource())
				return plogotlp.NewExportRequestFromLogs(logs)
			},
			rejected: func(payload []byte) (int64, error) {
				response := plogotlp.NewExportResponse()
				err := response.UnmarshalProto(payload)
				return response.PartialSuccess().RejectedLogRecords(), err
			},
		},
		{
			path: TracesPath, table: "otel_traces", days: 7,
			request: func(now time.Time) interface{ MarshalProto() ([]byte, error) } {
				traces := testTraces(now)
				testTraces(now).ResourceSpans().At(0).CopyTo(traces.ResourceSpans().AppendEmpty())
				placeOtherWorkspace(traces.ResourceSpans().At(1).Resource())
				return ptraceotlp.NewExportRequestFromTraces(traces)
			},
			rejected: func(payload []byte) (int64, error) {
				response := ptraceotlp.NewExportResponse()
				err := response.UnmarshalProto(payload)
				return response.PartialSuccess().RejectedSpans(), err
			},
		},
		{
			path: MetricsPath, table: "otel_metrics_gauge", days: 90,
			request: func(now time.Time) interface{ MarshalProto() ([]byte, error) } {
				metrics := testMetrics(now)
				testMetrics(now).ResourceMetrics().At(0).CopyTo(metrics.ResourceMetrics().AppendEmpty())
				placeOtherWorkspace(metrics.ResourceMetrics().At(1).Resource())
				return pmetricotlp.NewExportRequestFromMetrics(metrics)
			},
			rejected: func(payload []byte) (int64, error) {
				response := pmetricotlp.NewExportResponse()
				err := response.UnmarshalProto(payload)
				return response.PartialSuccess().RejectedDataPoints(), err
			},
		},
	}
	for _, batch := range batches {
		t.Run(batch.table, func(t *testing.T) {
			f := newIngestFixture(t)
			writer := f.startedWriter(t)
			cp := newPlacedControlPlane(t)
			service := newGatedService(writer.Consumers(), cp)
			httpURL, _ := startServers(t, service)
			now := time.Now().UTC().Truncate(time.Second)
			priming, err := ptraceotlp.NewExportRequest().MarshalProto()
			if err != nil {
				t.Fatalf("marshal traces: %v", err)
			}
			postOTLP(t, httpURL+TracesPath, cp.bearer(), priming)

			cp.Update(func(state *ingesttest.State) {
				state.Windows = nil
				delete(state.WorkspaceRetention, testWorkspaceID)
			})
			cp.Place(testOtherWorkspaceID, now.Add(-time.Minute), time.Time{})
			body, err := batch.request(now).MarshalProto()
			if err != nil {
				t.Fatalf("marshal %s: %v", batch.table, err)
			}
			rejected, err := batch.rejected(postOTLP(t, httpURL+batch.path, cp.bearer(), body))
			if err != nil || rejected != 1 {
				t.Fatalf("rejected %d records (decode error %v), want the deleted workspace's one", rejected, err)
			}

			var workspace string
			var days uint32
			var stored uint64
			query := "SELECT any(WorkspaceId), any(RetentionDays), count() FROM " + f.database + "." + batch.table
			if err := f.admin.QueryRow(t.Context(), query).Scan(&workspace, &days, &stored); err != nil {
				t.Fatalf("read the stored rows: %v", err)
			}
			if stored != 1 || workspace != testOtherWorkspaceID || days != batch.days {
				t.Fatalf("stored %d rows, first of %s keeping %d days; want one of %s keeping %d",
					stored, workspace, days, testOtherWorkspaceID, batch.days)
			}
		})
	}
}

func clusterLevel(resource pcommon.Resource) {
	resource.Attributes().Remove(workspaceAttribute)
	resource.Attributes().PutStr(clusterAttribute, testForgedClusterID)
}

func TestClusterLevelRowsStayOutOfTenantQueries(t *testing.T) {
	f := newIngestFixture(t)
	writer := f.startedWriter(t)
	cp := newPlacedControlPlane(t)
	service := newGatedService(writer.Consumers(), cp)
	httpURL, tracesClient := startServers(t, service)

	now := time.Now().UTC().Truncate(time.Second)
	logs := testLogs(now)
	testLogs(now).ResourceLogs().At(0).CopyTo(logs.ResourceLogs().AppendEmpty())
	clusterLevel(logs.ResourceLogs().At(1).Resource())
	traces := testTraces(now)
	testTraces(now).ResourceSpans().At(0).CopyTo(traces.ResourceSpans().AppendEmpty())
	clusterLevel(traces.ResourceSpans().At(1).Resource())
	metrics := testMetrics(now)
	testMetrics(now).ResourceMetrics().At(0).CopyTo(metrics.ResourceMetrics().AppendEmpty())
	clusterLevel(metrics.ResourceMetrics().At(1).Resource())

	logsBody, err := plogotlp.NewExportRequestFromLogs(logs).MarshalProto()
	if err != nil {
		t.Fatalf("marshal logs: %v", err)
	}
	postOTLP(t, httpURL+LogsPath, cp.bearer(), logsBody)
	metricsBody, err := pmetricotlp.NewExportRequestFromMetrics(metrics).MarshalProto()
	if err != nil {
		t.Fatalf("marshal metrics: %v", err)
	}
	postOTLP(t, httpURL+MetricsPath, cp.bearer(), metricsBody)
	tracesCtx := metadata.AppendToOutgoingContext(t.Context(), authorizationMetadata, cp.bearer())
	if _, err = tracesClient.Export(tracesCtx, ptraceotlp.NewExportRequestFromTraces(traces)); err != nil {
		t.Fatalf("export traces: %v", err)
	}

	for _, table := range []string{"otel_logs", "otel_traces", "otel_metrics_gauge"} {
		var count uint64
		query := "SELECT count() FROM " + f.database + "." + table +
			" WHERE WorkspaceId = '' AND ResourceAttributes[?] = ?"
		row := f.admin.QueryRow(t.Context(), query, clusterAttribute, testClusterID)
		if scanErr := row.Scan(&count); scanErr != nil {
			t.Fatalf("operator read of %s: %v", table, scanErr)
		}
		if count != 1 {
			t.Fatalf(
				"operator read of %s found %d cluster-level rows stamped with %s, want 1",
				table,
				count,
				testClusterID,
			)
		}
	}

	reader := f.reader(t)
	start := now.Add(-testWindow)
	end := now.Add(testWindow)
	queried, err := reader.QueryLogs(t.Context(), chClient.LogQuery{
		WorkspaceID: testWorkspaceID,
		Start:       start,
		End:         end,
		Limit:       testQueryLimit,
		Order:       observabilityv1.LogOrder_LOG_ORDER_NEWEST_FIRST,
	})
	if err != nil {
		t.Fatalf("QueryLogs: %v", err)
	}
	entries := queried.GetEntries()
	if len(entries) != 1 {
		t.Fatalf("QueryLogs returned %d entries, want only the workspace's record", len(entries))
	}
	traceResult, err := reader.GetTrace(
		t.Context(),
		&observabilityv1.GetTraceRequest{
			Params: &observabilityv1.GetTraceParams{
				TraceId: testTraceID.String(),
			},
			Scope: &observabilityv1.Scope{WorkspaceId: testWorkspaceID},
		},
	)
	if err != nil {
		t.Fatalf("GetTrace: %v", err)
	}
	if len(traceResult.GetSpans()) != 1 {
		t.Fatalf("GetTrace returned %d spans, want only the workspace's span", len(traceResult.GetSpans()))
	}
	series, err := reader.QueryMetrics(
		t.Context(),
		&chClient.MetricsQuery{
			QueryMetricsParams: &observabilityv1.QueryMetricsParams{
				Region:          testRegion,
				StartTime:       timestamppb.New(start),
				EndTime:         timestamppb.New(end),
				MetricName:      testMetricName,
				IntervalSeconds: testIntervalSeconds,
				Aggregation:     sumAggregation,
			},
			WorkspaceID:   testWorkspaceID,
			EnvironmentID: testEnvironmentID,
			ResourceIDs:   []string{testResourceID},
		},
	)
	if err != nil {
		t.Fatalf("QueryMetrics: %v", err)
	}
	if len(series) != 1 || len(series[0].GetPoints()) != 1 || series[0].GetPoints()[0].GetValue() != testMetricValue {
		t.Fatalf("QueryMetrics = %v, want only the workspace's point summed", series)
	}
}

func (f *ingestFixture) reader(t *testing.T) *chClient.Client {
	t.Helper()
	client, err := chClient.NewClient(f.adminDSN, f.database, testMaxConns, testQueryTimeout)
	if err != nil {
		t.Fatalf("open reader: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

func TestCheckSchemaNeedsTheMigratedTables(t *testing.T) {
	f := newIngestFixture(t)
	writer := f.writer(t)
	conn := f.ingestConn(t)
	if err := f.admin.Exec(t.Context(), "CREATE DATABASE "+f.database); err != nil {
		t.Fatalf("create database: %v", err)
	}
	if err := CheckSchema(t.Context(), conn, f.database, writer.Tables()); !errors.Is(err, errTableMissing) {
		t.Fatalf("CheckSchema before migrations = %v, want %v", err, errTableMissing)
	}
	f.migrate(t)
	if err := CheckSchema(t.Context(), conn, f.database, writer.Tables()); err != nil {
		t.Fatalf("CheckSchema after migrations = %v", err)
	}
}

func TestIngestWorksWhenTheServerLocksLogQueries(t *testing.T) {
	f := newIngestFixture(t)
	writerURL, err := url.Parse(f.ingestDSN)
	if err != nil {
		t.Fatalf("parse ingest DSN: %v", err)
	}
	lock := "ALTER USER " + writerURL.User.Username() + " SETTINGS log_queries = 1 READONLY"
	if err := f.admin.Exec(t.Context(), lock); err != nil {
		t.Fatalf("%s: %v", lock, err)
	}
	writer := f.startedWriter(t)
	if err := writer.Consumers().Logs.ConsumeLogs(t.Context(), testLogs(time.Now().UTC())); err != nil {
		t.Fatalf("ConsumeLogs: %v", err)
	}
}

func TestEveryRequestOfAFailedInsertGetsARetryableError(t *testing.T) {
	const requests = 5
	f := newIngestFixture(t)
	writer := f.startedWriter(t)
	if err := f.admin.Exec(t.Context(), "DROP TABLE "+f.database+"."+writer.Tables()[0]); err != nil {
		t.Fatalf("drop the logs table: %v", err)
	}
	results := make([]error, requests)
	var wg sync.WaitGroup
	for i := range requests {
		wg.Go(func() { results[i] = writer.Consumers().Logs.ConsumeLogs(t.Context(), testLogs(time.Now().UTC())) })
	}
	wg.Wait()
	for i, err := range results {
		status, _, public := publicError(err)
		if err == nil || status != http.StatusServiceUnavailable || !errors.Is(public, errStorageUnavailable) {
			t.Errorf("request %d: %v answered %d %v, want a retryable %d", i, err, status, public,
				http.StatusServiceUnavailable)
		}
	}
}

func TestAShutDownWriterRefusesRecordsWithARetryableError(t *testing.T) {
	f := newIngestFixture(t)
	writer := f.startedWriter(t)
	if err := writer.Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), testQueryTimeout)
	defer cancel()
	err := writer.Consumers().Logs.ConsumeLogs(ctx, testLogs(time.Now().UTC()))
	if !errors.Is(err, errWriterClosed) {
		t.Fatalf("ConsumeLogs after Shutdown = %v, want %v", err, errWriterClosed)
	}
	if status, _, public := publicError(err); status != http.StatusServiceUnavailable ||
		!errors.Is(public, errStorageUnavailable) {
		t.Fatalf("answer = %d %v, want a retryable %d", status, public, http.StatusServiceUnavailable)
	}
}

func TestSystemTelemetryIsStoredUnderTheSystemTenant(t *testing.T) {
	f := newIngestFixture(t)
	writer := f.startedWriter(t)
	cp := newPlacedControlPlane(t)
	service := newGatedService(writer.Consumers(), cp)
	httpURL, _ := startServers(t, service)

	now := time.Now().UTC().Truncate(time.Second)
	body, err := plogotlp.NewExportRequestFromLogs(testLogs(now)).MarshalProto()
	if err != nil {
		t.Fatalf("marshal logs: %v", err)
	}
	postOTLP(t, httpURL+LogsPath, bearer.Header(testSystemToken), body)
	platform, err := plogotlp.NewExportRequestFromLogs(platformLogs(now, "")).MarshalProto()
	if err != nil {
		t.Fatalf("marshal platform logs: %v", err)
	}
	postOTLP(t, httpURL+LogsPath, cp.bearer(), platform)

	rows, err := f.admin.Query(
		t.Context(),
		"SELECT WorkspaceId, OrganizationId, RetentionDays, ResourceAttributes[?] FROM "+
			f.database+".otel_logs ORDER BY ResourceAttributes[?]",
		clusterAttribute,
		clusterAttribute,
	)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close()
	var clusters []string
	for rows.Next() {
		var workspaceID, organizationID, clusterID string
		var days uint32
		if err := rows.Scan(&workspaceID, &organizationID, &days, &clusterID); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if workspaceID != systemtenant.WorkspaceID || organizationID != "" || days != testSystemDays {
			t.Fatalf(
				"row from %s: workspace %q, organization %q, %d days",
				clusterID,
				workspaceID,
				organizationID,
				days,
			)
		}
		clusters = append(clusters, clusterID)
	}
	if !slices.Equal(clusters, []string{testClusterID, systemtenant.ControlPlaneClusterID}) {
		t.Fatalf("system rows came from %v, want the cluster and the control plane", clusters)
	}
}

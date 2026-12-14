package ingest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	telemetryv1 "github.com/team-loco/loco/gen/go/loco/telemetry/v1"
	"github.com/team-loco/loco/gen/go/loco/telemetry/v1/telemetryv1connect"
	"github.com/team-loco/loco/internal/bearer"
	"github.com/team-loco/loco/internal/ingesttoken"
	"github.com/team-loco/loco/internal/otelsetup"
	"github.com/team-loco/loco/internal/systemtenant"
)

const (
	purgeWaitTimeout = time.Minute
	purgePollPeriod  = 100 * time.Millisecond
)

type tenant struct{ organization, workspace, resource string }

var (
	purgedResource  = tenant{organization: "org-a", workspace: "workspace-a1", resource: "resource-a1-1"}
	siblingResource = tenant{
		organization: purgedResource.organization,
		workspace:    purgedResource.workspace,
		resource:     "resource-a1-2",
	}
	otherWorkspace = tenant{
		organization: purgedResource.organization,
		workspace:    "workspace-a2",
		resource:     "resource-a2-1",
	}
	otherOrg    = tenant{organization: "org-b", workspace: "workspace-b1", resource: "resource-b1-1"}
	everyTenant = []tenant{purgedResource, siblingResource, otherWorkspace, otherOrg}
)

func (t tenant) describe(resource pcommon.Resource) {
	attrs := resource.Attributes()
	attrs.PutStr("loco.organization.id", t.organization)
	attrs.PutStr("loco.workspace.id", t.workspace)
	attrs.PutStr("loco.resource.id", t.resource)
	attrs.PutStr(retentionAttribute, "30")
}

func (t tenant) logs(now time.Time) plog.Logs {
	logs := plog.NewLogs()
	resourceLogs := logs.ResourceLogs().AppendEmpty()
	t.describe(resourceLogs.Resource())
	record := resourceLogs.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	record.SetTimestamp(pcommon.NewTimestampFromTime(now))
	record.Body().SetStr(testIngestedLogBody)
	return logs
}

func (t tenant) traces(now time.Time) ptrace.Traces {
	traces := ptrace.NewTraces()
	resourceSpans := traces.ResourceSpans().AppendEmpty()
	t.describe(resourceSpans.Resource())
	span := resourceSpans.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.SetName(testSpanName)
	var traceID pcommon.TraceID
	copy(traceID[:], t.resource)
	span.SetTraceID(traceID)
	span.SetSpanID(testSpanID)
	span.SetStartTimestamp(pcommon.NewTimestampFromTime(now))
	span.SetEndTimestamp(pcommon.NewTimestampFromTime(now.Add(testSpanDuration)))
	return traces
}

// metrics holds one data point of every metric type, so each metric table gets a row.
func (t tenant) metrics(now time.Time) pmetric.Metrics {
	metrics := pmetric.NewMetrics()
	resourceMetrics := metrics.ResourceMetrics().AppendEmpty()
	t.describe(resourceMetrics.Resource())
	scope := resourceMetrics.ScopeMetrics().AppendEmpty().Metrics()
	stamp := pcommon.NewTimestampFromTime(now)
	gauge := scope.AppendEmpty()
	gauge.SetName("purge.gauge")
	gauge.SetEmptyGauge().DataPoints().AppendEmpty().SetTimestamp(stamp)
	sum := scope.AppendEmpty()
	sum.SetName("purge.sum")
	sum.SetEmptySum().DataPoints().AppendEmpty().SetTimestamp(stamp)
	histogram := scope.AppendEmpty()
	histogram.SetName("purge.histogram")
	histogram.SetEmptyHistogram().DataPoints().AppendEmpty().SetTimestamp(stamp)
	exponential := scope.AppendEmpty()
	exponential.SetName("purge.exponential")
	exponential.SetEmptyExponentialHistogram().DataPoints().AppendEmpty().SetTimestamp(stamp)
	summary := scope.AppendEmpty()
	summary.SetName("purge.summary")
	summary.SetEmptySummary().DataPoints().AppendEmpty().SetTimestamp(stamp)
	return metrics
}

// purgeServer serves purges on conn behind the purge token check of the control plane's keys.
func purgeServer(t *testing.T, cp *controlPlane, conn driver.Conn, database string) *httptest.Server {
	t.Helper()
	server, err := NewPurgeServer(cp.gate(), conn, database)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	httpServer := httptest.NewServer(mux)
	t.Cleanup(httpServer.Close)
	return httpServer
}

func purgeClient(
	t *testing.T,
	cp *controlPlane,
	conn driver.Conn,
	database string,
) telemetryv1connect.TelemetryServiceClient {
	t.Helper()
	httpServer := purgeServer(t, cp, conn, database)
	transport := connecthttp.NewTransport(httpServer.Client(), httpServer.URL)
	return telemetryv1connect.NewTelemetryServiceClient(connect.NewClient(transport))
}

func (c *controlPlane) purgeToken() string {
	c.t.Helper()
	token, _, err := ingesttoken.SignPurge(c.t.Context(), c.SigningKey(), time.Now(), testTokenLifetime)
	if err != nil {
		c.t.Fatal(err)
	}
	return token
}

func purge(
	ctx context.Context,
	client telemetryv1connect.TelemetryServiceClient,
	token string,
	req *telemetryv1.PurgeRequest,
) error {
	return purgeWith(ctx, client, bearer.Header(token), req)
}

func purgeWith(
	ctx context.Context,
	client telemetryv1connect.TelemetryServiceClient,
	authorization string,
	req *telemetryv1.PurgeRequest,
) error {
	ctx, info := connect.NewClientContext(ctx)
	info.RequestHeader().Set(authorizationHeader, authorization)
	carrier := propagation.HeaderCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	for _, key := range carrier.Keys() {
		info.RequestHeader().Set(key, carrier.Get(key))
	}
	_, err := client.Purge(ctx, req)
	return err
}

func TestPurgeRefusesEveryTokenButAPurgeToken(t *testing.T) {
	cp := newControlPlane(t)
	client := purgeClient(t, cp, nil, "unused")
	req := &telemetryv1.PurgeRequest{Scope: &telemetryv1.PurgeRequest_WorkspaceId{WorkspaceId: testWorkspaceID}}
	for name, authorization := range map[string]string{
		"no token":     "",
		"ingest token": cp.bearer(),
		"system token": bearer.Header(testSystemToken),
	} {
		if err := purgeWith(
			t.Context(),
			client,
			authorization,
			req,
		); connect.CodeOf(
			err,
		) != connect.CodeUnauthenticated {
			t.Errorf("%s: code = %s (%v), want %s", name, connect.CodeOf(err), err, connect.CodeUnauthenticated)
		}
	}
}

func TestPurgeRefusesAnUnauthenticatedCallBeforeReadingItsBody(t *testing.T) {
	cp := newControlPlane(t)
	server := purgeServer(t, cp, nil, "unused")
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		server.URL+telemetryv1connect.TelemetryServicePurgeProcedure, strings.NewReader("{not json"))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil {
		t.Error(err)
	}
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusUnauthorized)
	}
}

func TestPurgeRefusesAnEmptyScope(t *testing.T) {
	cp := newControlPlane(t)
	client := purgeClient(t, cp, nil, "unused")
	for name, req := range map[string]*telemetryv1.PurgeRequest{
		"no scope": {},
		"no resource": {Scope: &telemetryv1.PurgeRequest_Resource{
			Resource: &telemetryv1.ResourceScope{WorkspaceId: testWorkspaceID},
		}},
		"no workspace": {Scope: &telemetryv1.PurgeRequest_WorkspaceId{}},
		"no org":       {Scope: &telemetryv1.PurgeRequest_OrganizationId{}},
		"no bucket":    {Scope: &telemetryv1.PurgeRequest_Buckets{Buckets: &telemetryv1.BucketScope{}}},
	} {
		if err := purge(t.Context(), client, cp.purgeToken(), req); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: code = %s (%v), want %s", name, connect.CodeOf(err), err, connect.CodeInvalidArgument)
		}
	}
}

func TestPurgeCoversEveryTelemetryTable(t *testing.T) {
	f := newIngestFixture(t)
	f.migrate(t)
	rows, err := f.admin.Query(t.Context(),
		"SELECT DISTINCT table FROM system.columns WHERE database = ? AND name = 'WorkspaceId' AND table IN "+
			"(SELECT name FROM system.tables WHERE database = ? AND engine LIKE '%MergeTree')",
		f.database, f.database)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, table)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(tables)
	want := slices.Sorted(slices.Values(purgeTables))
	if !slices.Equal(tables, want) {
		t.Fatalf("tables with a WorkspaceId = %v, purge deletes from %v", tables, want)
	}
}

func TestPurgeDeletesOnlyTheScopesRows(t *testing.T) {
	f := newIngestFixture(t)
	writer := f.startedWriter(t)
	now := time.Now()
	consumers := writer.Consumers()
	for _, tenant := range everyTenant {
		if err := consumers.Logs.ConsumeLogs(t.Context(), tenant.logs(now)); err != nil {
			t.Fatal(err)
		}
		if err := consumers.Traces.ConsumeTraces(t.Context(), tenant.traces(now)); err != nil {
			t.Fatal(err)
		}
		if err := consumers.Metrics.ConsumeMetrics(t.Context(), tenant.metrics(now)); err != nil {
			t.Fatal(err)
		}
	}
	cp := newControlPlane(t)
	client := purgeClient(t, cp, f.ingestConn(t), f.database)
	f.waitForRows(t, everyTenant)

	steps := []struct {
		req  *telemetryv1.PurgeRequest
		left []tenant
	}{
		{
			&telemetryv1.PurgeRequest{Scope: &telemetryv1.PurgeRequest_Resource{Resource: &telemetryv1.ResourceScope{
				WorkspaceId: purgedResource.workspace, ResourceId: purgedResource.resource,
			}}},
			[]tenant{siblingResource, otherWorkspace, otherOrg},
		},
		{
			&telemetryv1.PurgeRequest{
				Scope: &telemetryv1.PurgeRequest_WorkspaceId{WorkspaceId: otherWorkspace.workspace},
			},
			[]tenant{siblingResource, otherOrg},
		},
		{
			&telemetryv1.PurgeRequest{
				Scope: &telemetryv1.PurgeRequest_OrganizationId{OrganizationId: otherOrg.organization},
			},
			[]tenant{siblingResource},
		},
	}
	for _, step := range steps {
		if err := purge(t.Context(), client, cp.purgeToken(), step.req); err != nil {
			t.Fatalf("Purge(%v): %v", step.req, err)
		}
		f.waitForRows(t, step.left)
	}
}

// waitForRows waits until every telemetry table holds rows of exactly the given tenants' resources.
func (f *ingestFixture) waitForRows(t *testing.T, tenants []tenant) {
	t.Helper()
	want := make([]string, 0, len(tenants))
	for _, tenant := range tenants {
		want = append(want, tenant.resource)
	}
	slices.Sort(want)
	deadline := time.Now().Add(purgeWaitTimeout)
	for {
		missing := ""
		var got []string
		for _, table := range purgeTables {
			var err error
			if got, err = f.resources(t, table); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, want) {
				missing = table
				break
			}
		}
		if missing == "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s holds resources %v, want %v", missing, got, want)
		}
		time.Sleep(purgePollPeriod)
	}
}

func (f *ingestFixture) resources(t *testing.T, table string) ([]string, error) {
	t.Helper()
	rows, err := f.admin.Query(
		t.Context(),
		"SELECT DISTINCT ResourceId FROM "+f.database+"."+table+" ORDER BY ResourceId",
	)
	if err != nil {
		return nil, err
	}
	var resources []string
	for rows.Next() {
		var resource string
		if err := rows.Scan(&resource); err != nil {
			return nil, err
		}
		resources = append(resources, resource)
	}
	return resources, rows.Err()
}

// The API's purge job and the deletes it causes appear as one trace. A refused call records no span.
func TestPurgeContinuesTheCallersTrace(t *testing.T) {
	f := newIngestFixture(t)
	f.migrate(t)
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(otelsetup.Sampler()),
		sdktrace.WithSpanProcessor(recorder),
	)
	installTracing(t, provider)
	previousPropagator := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTextMapPropagator(previousPropagator) })

	cp := newControlPlane(t)
	client := purgeClient(t, cp, f.ingestConn(t), f.database)
	req := &telemetryv1.PurgeRequest{Scope: &telemetryv1.PurgeRequest_WorkspaceId{WorkspaceId: testWorkspaceID}}
	ctx, caller := provider.Tracer("test").Start(t.Context(), "purge job")
	if err := purgeWith(ctx, client, cp.bearer(), req); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("ingest token: code = %s (%v), want %s", connect.CodeOf(err), err, connect.CodeUnauthenticated)
	}
	if err := purge(ctx, client, cp.purgeToken(), req); err != nil {
		t.Fatal(err)
	}
	caller.End()

	var server sdktrace.ReadOnlySpan
	deletes := map[string]sdktrace.ReadOnlySpan{}
	for _, span := range recorder.Ended() {
		switch span.SpanKind() {
		case trace.SpanKindServer:
			if server != nil {
				t.Fatalf("server spans %q and %q, want one for the authorized call", server.Name(), span.Name())
			}
			server = span
		case trace.SpanKindClient:
			deletes[span.Name()] = span
		default:
		}
	}
	if server == nil {
		t.Fatal("no server span for the authorized purge")
	}
	if server.Parent().SpanID() != caller.SpanContext().SpanID() {
		t.Errorf(
			"purge span parent = %s, want the caller's span %s",
			server.Parent().SpanID(),
			caller.SpanContext().SpanID(),
		)
	}
	for _, table := range purgeTables {
		span, ok := deletes["DELETE "+table]
		if !ok {
			t.Errorf("no client span for the delete from %s", table)
			continue
		}
		if span.Parent().SpanID() != server.SpanContext().SpanID() {
			t.Errorf(
				"DELETE %s parent = %s, want the purge span %s",
				table,
				span.Parent().SpanID(),
				server.SpanContext().SpanID(),
			)
		}
	}
}

func TestPurgeDeletesTheBucketsRecordsAndUsage(t *testing.T) {
	f := newIngestFixture(t)
	f.migrate(t)
	now := time.Now()
	// The gateway's S3 route files records with no workspace and the bucket's name as resource; the
	// store's usage gauges sit under the system tenant with the bucket in Attributes.
	for _, name := range []string{"purged-0a1b2c3d", "kept-0a1b2c3d"} {
		if err := f.admin.Exec(t.Context(),
			"INSERT INTO "+f.database+".otel_logs (Timestamp, ResourceAttributes) VALUES (?, ?)",
			now, map[string]string{"loco.resource.id": name, retentionAttribute: "30"},
		); err != nil {
			t.Fatal(err)
		}
		for _, table := range bucketUsageTables {
			if err := f.admin.Exec(t.Context(),
				"INSERT INTO "+f.database+"."+table+" (ResourceAttributes, Attributes, MetricName, TimeUnix) "+
					"VALUES (?, ?, 'rustfs_bucket_usage_objects_total', ?)",
				map[string]string{"loco.workspace.id": systemtenant.WorkspaceID, retentionAttribute: "30"},
				map[string]string{"bucket": name}, now,
			); err != nil {
				t.Fatal(err)
			}
		}
	}
	cp := newControlPlane(t)
	client := purgeClient(t, cp, f.ingestConn(t), f.database)
	if err := purge(t.Context(), client, cp.purgeToken(), &telemetryv1.PurgeRequest{
		Scope: &telemetryv1.PurgeRequest_Buckets{Buckets: &telemetryv1.BucketScope{Names: []string{"purged-0a1b2c3d"}}},
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(purgeWaitTimeout)
	for {
		var logs, gauges, sums []string
		for query, into := range map[string]*[]string{
			"SELECT ResourceId FROM " + f.database + ".otel_logs ORDER BY ResourceId":                  &logs,
			"SELECT Attributes['bucket'] FROM " + f.database + ".otel_metrics_gauge ORDER BY TimeUnix": &gauges,
			"SELECT Attributes['bucket'] FROM " + f.database + ".otel_metrics_sum ORDER BY TimeUnix":   &sums,
		} {
			rows, err := f.admin.Query(t.Context(), query)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var value string
				if err = rows.Scan(&value); err != nil {
					t.Fatal(err)
				}
				*into = append(*into, value)
			}
			if err = rows.Err(); err != nil {
				t.Fatal(err)
			}
		}
		kept := []string{"kept-0a1b2c3d"}
		if slices.Equal(logs, kept) && slices.Equal(gauges, kept) && slices.Equal(sums, kept) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("after the purge, logs hold %v, gauges %v and sums %v, want only %v", logs, gauges, sums, kept)
		}
		time.Sleep(purgePollPeriod)
	}
}

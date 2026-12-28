package ingest

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"go.opentelemetry.io/otel/attribute"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"golang.org/x/sync/semaphore"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const (
	testSharedBytes = 2000
	testRowsPerList = 50
	testElements    = 500
	testBudget      = 100
)

func sharedText() string { return strings.Repeat("s", testSharedBytes) }

func fillScope(scope pcommon.InstrumentationScope) {
	scope.SetName(sharedText())
	scope.SetVersion(sharedText())
	scope.Attributes().PutStr("scope", sharedText())
}

func fillResource(resource pcommon.Resource) {
	tenantResource(resource)
	resource.Attributes().PutStr(serviceNameAttribute, sharedText())
	resource.Attributes().PutInt("shared.int", 7)
	// A row stores a map as JSON, which writes this character in 6 bytes.
	resource.Attributes().PutEmptyMap("shared.map").PutStr("key", strings.Repeat("\x01", testSharedBytes))
}

func textAttributes(attributes pcommon.Map) { attributes.PutStr("own", sharedText()) }

func noAttributes(pcommon.Map) {}

func appendLogs(logs plog.Logs, now time.Time, fill func(plog.LogRecord)) {
	resource := logs.ResourceLogs().AppendEmpty()
	fillResource(resource.Resource())
	resource.SetSchemaUrl(sharedText())
	scope := resource.ScopeLogs().AppendEmpty()
	fillScope(scope.Scope())
	scope.SetSchemaUrl(sharedText())
	for range testRowsPerList {
		record := scope.LogRecords().AppendEmpty()
		record.SetTimestamp(pcommon.NewTimestampFromTime(now))
		fill(record)
	}
}

func appendSpans(traces ptrace.Traces, now time.Time, fill func(ptrace.Span)) {
	resource := traces.ResourceSpans().AppendEmpty()
	fillResource(resource.Resource())
	scope := resource.ScopeSpans().AppendEmpty()
	fillScope(scope.Scope())
	// The spans table has no column for scope attributes.
	scope.Scope().Attributes().Clear()
	for range testRowsPerList {
		span := scope.Spans().AppendEmpty()
		span.SetStartTimestamp(pcommon.NewTimestampFromTime(now))
		fill(span)
	}
}

// appendMetrics adds one metric of each type, with several data points each.
func appendMetrics(metrics pmetric.Metrics, now time.Time, exemplars, buckets int, attributes func(pcommon.Map)) {
	resource := metrics.ResourceMetrics().AppendEmpty()
	fillResource(resource.Resource())
	resource.SetSchemaUrl(sharedText())
	scope := resource.ScopeMetrics().AppendEmpty()
	fillScope(scope.Scope())
	scope.SetSchemaUrl(sharedText())
	metric := func() pmetric.Metric {
		metric := scope.Metrics().AppendEmpty()
		metric.SetName(sharedText())
		metric.SetDescription(sharedText())
		metric.SetUnit(sharedText())
		return metric
	}
	at := pcommon.NewTimestampFromTime(now)
	gauge, sum := metric().SetEmptyGauge(), metric().SetEmptySum()
	sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
	histogram, exponential := metric().SetEmptyHistogram(), metric().SetEmptyExponentialHistogram()
	histogram.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
	exponential.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
	summary := metric().SetEmptySummary()
	fill := func(own pcommon.Map, all pmetric.ExemplarSlice) {
		attributes(own)
		for range exemplars {
			exemplar := all.AppendEmpty()
			exemplar.SetTimestamp(at)
			attributes(exemplar.FilteredAttributes())
		}
	}
	for range testRowsPerList {
		for _, points := range []pmetric.NumberDataPointSlice{gauge.DataPoints(), sum.DataPoints()} {
			point := points.AppendEmpty()
			point.SetTimestamp(at)
			fill(point.Attributes(), point.Exemplars())
		}
		classic := histogram.DataPoints().AppendEmpty()
		classic.SetTimestamp(at)
		classic.BucketCounts().FromRaw(make([]uint64, buckets))
		classic.ExplicitBounds().FromRaw(make([]float64, buckets))
		fill(classic.Attributes(), classic.Exemplars())
		sparse := exponential.DataPoints().AppendEmpty()
		sparse.SetTimestamp(at)
		sparse.Positive().BucketCounts().FromRaw(make([]uint64, buckets))
		sparse.Negative().BucketCounts().FromRaw(make([]uint64, buckets))
		fill(sparse.Attributes(), sparse.Exemplars())
		quantiles := summary.DataPoints().AppendEmpty()
		quantiles.SetTimestamp(at)
		attributes(quantiles.Attributes())
		for range buckets {
			quantiles.QuantileValues().AppendEmpty()
		}
	}
}

func requestCost(t *testing.T, message protoreflect.MessageDescriptor, request otlpResponse) cost {
	t.Helper()
	body, err := request.MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	_, size, _, err := limitRows(message, body, math.MaxInt64)
	if err != nil {
		t.Fatal(err)
	}
	return size
}

func logsCost(t *testing.T, logs plog.Logs) cost {
	t.Helper()
	return requestCost(t, logsMessage(), plogotlp.NewExportRequestFromLogs(logs))
}

func logsMessage() protoreflect.MessageDescriptor {
	return (&collogspb.ExportLogsServiceRequest{}).ProtoReflect().Descriptor()
}

func tracesMessage() protoreflect.MessageDescriptor {
	return (&coltracepb.ExportTraceServiceRequest{}).ProtoReflect().Descriptor()
}

func metricsMessage() protoreflect.MessageDescriptor {
	return (&colmetricspb.ExportMetricsServiceRequest{}).ProtoReflect().Descriptor()
}

// TestExpansionCoversTheRowsStored checks that the cost covers the rows, and at most twice over with long texts.
func TestExpansionCoversTheRowsStored(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name      string
		fill      func(plog.Logs, ptrace.Traces, pmetric.Metrics)
		longTexts bool
	}{
		{"long texts", func(logs plog.Logs, traces ptrace.Traces, metrics pmetric.Metrics) {
			appendLogs(logs, now, func(record plog.LogRecord) {
				record.Body().SetStr(sharedText())
				record.SetSeverityText(sharedText())
				record.SetEventName(sharedText())
				textAttributes(record.Attributes())
			})
			appendSpans(traces, now, func(span ptrace.Span) {
				span.SetName(sharedText())
				span.TraceState().FromRaw(sharedText())
				span.Status().SetMessage(sharedText())
				textAttributes(span.Attributes())
				event, link := span.Events().AppendEmpty(), span.Links().AppendEmpty()
				event.SetName(sharedText())
				textAttributes(event.Attributes())
				link.TraceState().FromRaw(sharedText())
				textAttributes(link.Attributes())
			})
			appendMetrics(metrics, now, 1, 1, textAttributes)
		}, true},
		{"attributes", func(logs plog.Logs, _ ptrace.Traces, _ pmetric.Metrics) {
			appendLogs(logs, now, func(record plog.LogRecord) {
				for i := range testElements {
					record.Attributes().PutEmpty(strconv.Itoa(i))
				}
			})
		}, false},
		{"events", func(_ plog.Logs, traces ptrace.Traces, _ pmetric.Metrics) {
			appendSpans(traces, now, func(span ptrace.Span) {
				for range testElements {
					span.Events().AppendEmpty()
				}
			})
		}, false},
		{"links", func(_ plog.Logs, traces ptrace.Traces, _ pmetric.Metrics) {
			appendSpans(traces, now, func(span ptrace.Span) {
				for range testElements {
					span.Links().AppendEmpty()
				}
			})
		}, false},
		{"exemplars", func(_ plog.Logs, _ ptrace.Traces, metrics pmetric.Metrics) {
			appendMetrics(metrics, now, testElements, 0, noAttributes)
		}, false},
		{"buckets and quantiles", func(_ plog.Logs, _ ptrace.Traces, metrics pmetric.Metrics) {
			appendMetrics(metrics, now, 0, testElements, noAttributes)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newIngestFixture(t)
			writer := f.startedWriter(t)
			logs, traces, metrics := plog.NewLogs(), ptrace.NewTraces(), pmetric.NewMetrics()
			tc.fill(logs, traces, metrics)
			for i, table := range writer.Tables() {
				var err error
				var size cost
				switch i {
				case 0:
					size, err = logsCost(t, logs), writer.ConsumeLogs(t.Context(), logs)
				case 1:
					size = requestCost(t, tracesMessage(), ptraceotlp.NewExportRequestFromTraces(traces))
					err = writer.ConsumeTraces(t.Context(), traces)
				default:
					one := oneMetric(metrics, i-2)
					size = requestCost(t, metricsMessage(), pmetricotlp.NewExportRequestFromMetrics(one))
					err = writer.ConsumeMetrics(t.Context(), one)
				}
				if err != nil {
					t.Fatal(err)
				}
				var stored int64
				row := f.admin.QueryRow(t.Context(), "SELECT toInt64(sum(byteSize(*))) FROM "+f.database+"."+table)
				if err := row.Scan(&stored); err != nil {
					t.Fatal(err)
				}
				tooLarge := tc.longTexts && size.expanded > 2*stored
				if size.expanded < stored || tooLarge {
					t.Errorf("%s: cost %d, stored %d", table, size.expanded, stored)
				}
			}
		})
	}
}

// oneMetric is a copy of metrics with only the metric of the index-th table in Writer.Tables' order.
func oneMetric(metrics pmetric.Metrics, index int) pmetric.Metrics {
	types := []pmetric.MetricType{
		pmetric.MetricTypeGauge, pmetric.MetricTypeSum, pmetric.MetricTypeSummary,
		pmetric.MetricTypeHistogram, pmetric.MetricTypeExponentialHistogram,
	}
	one := pmetric.NewMetrics()
	metrics.CopyTo(one)
	for _, resource := range one.ResourceMetrics().All() {
		resource.ScopeMetrics().At(0).Metrics().RemoveIf(func(metric pmetric.Metric) bool {
			return metric.Type() != types[index]
		})
	}
	return one
}

// collectorAttributes gives a resource the attributes worker collectors send with a Deployment's metrics.
func collectorAttributes(resource pcommon.Resource) {
	const uid = "01a12668-411a-73d6-80e3-c21f044d5e71"
	const image = "registry.example.com/loco/" + uid + "/" + uid
	for _, key := range []string{
		"loco.organization.id", workspaceAttribute, "loco.environment.id", "loco.resource.id", "loco.build.id",
		"k8s.pod.uid", "k8s.replicaset.uid", "k8s.cluster.uid", "service.instance.id",
	} {
		resource.Attributes().PutStr(key, uid)
	}
	for key, value := range map[string]string{
		"loco.region": "us-ca-1", "loco.replica": "5c9d7f456b-m7bpt", "service.version": "1.42.0",
		serviceNameAttribute: "storefront-checkout", "k8s.container.name": "app", "container.image.name": image,
		"k8s.node.name":       "lke561234-812345-0a1b2c3d0000",
		"k8s.namespace.name":  "loco-ws-" + uid,
		"k8s.deployment.name": "resource-" + uid,
		"k8s.replicaset.name": "resource-" + uid + "-5c9d7f456b",
	} {
		resource.Attributes().PutStr(key, value)
	}
	resource.Attributes().PutEmptySlice("container.image.tags").AppendEmpty().SetStr(uid)
	resource.Attributes().PutEmptySlice("container.image.repo_digests").AppendEmpty().
		SetStr(image + "@sha256:" + strings.Repeat("a", 64))
}

// TestAnOrdinaryBatchFitsTheLimit measures the largest batches worker collectors send, of short records.
// The sizes are the collector's batch limit and the proxy's expanded limit.
func TestAnOrdinaryBatchFitsTheLimit(t *testing.T) {
	const batchBytes, limit = 1 << 20, 80 << 20
	at := pcommon.NewTimestampFromTime(time.Now())
	logs, traces, metrics := plog.NewLogs(), ptrace.NewTraces(), pmetric.NewMetrics()
	resourceLogs := logs.ResourceLogs().AppendEmpty()
	collectorAttributes(resourceLogs.Resource())
	records := resourceLogs.ScopeLogs().AppendEmpty().LogRecords()
	resourceSpans := traces.ResourceSpans().AppendEmpty()
	collectorAttributes(resourceSpans.Resource())
	spans := resourceSpans.ScopeSpans().AppendEmpty().Spans()
	resourceMetrics := metrics.ResourceMetrics().AppendEmpty()
	collectorAttributes(resourceMetrics.Resource())
	metric := resourceMetrics.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	metric.SetName("http.server.active_requests")
	points := metric.SetEmptyGauge().DataPoints()
	for (&plog.ProtoMarshaler{}).ResourceLogsSize(resourceLogs) < batchBytes {
		for range testRowsPerList {
			record := records.AppendEmpty()
			record.SetTimestamp(at)
			record.SetObservedTimestamp(at)
			record.Body().SetStr("GET /healthz 200 1ms")
		}
	}
	for (&ptrace.ProtoMarshaler{}).ResourceSpansSize(resourceSpans) < batchBytes {
		for range testRowsPerList {
			span := spans.AppendEmpty()
			span.SetTraceID([16]byte{1})
			span.SetSpanID([8]byte{1})
			span.SetStartTimestamp(at)
			span.SetEndTimestamp(at)
			span.SetName("GET")
		}
	}
	for (&pmetric.ProtoMarshaler{}).ResourceMetricsSize(resourceMetrics) < batchBytes {
		for range testRowsPerList {
			point := points.AppendEmpty()
			point.SetStartTimestamp(at)
			point.SetTimestamp(at)
			point.SetDoubleValue(1)
			point.Attributes().PutStr("shard", "000000")
		}
	}
	for signal, size := range map[string]cost{
		"log records": logsCost(t, logs),
		"spans":       requestCost(t, tracesMessage(), ptraceotlp.NewExportRequestFromTraces(traces)),
		"data points": requestCost(t, metricsMessage(), pmetricotlp.NewExportRequestFromMetrics(metrics)),
	} {
		if size.expanded > limit {
			t.Errorf("%d %s expand to %d bytes, want at most %d", size.records, signal, size.expanded, limit)
		}
	}
}

// TestAWorkspaceWithOrdinaryRecordsIsKept has a smaller workspace whose few encoded bytes grow the most.
func TestAWorkspaceWithOrdinaryRecordsIsKept(t *testing.T) {
	const limit = 80 << 20
	growing := func(resource plog.ResourceLogs) {
		resource.Resource().Attributes().PutStr("shared", strings.Repeat("s", 8<<10))
		records := resource.ScopeLogs().AppendEmpty().LogRecords()
		for range 4000 {
			records.AppendEmpty().SetSeverityNumber(plog.SeverityNumberInfo)
		}
	}
	ordinary := func(resource plog.ResourceLogs) {
		collectorAttributes(resource.Resource())
		records := resource.ScopeLogs().AppendEmpty().LogRecords()
		for range 14500 {
			record := records.AppendEmpty()
			record.SetTimestamp(1)
			record.Body().SetStr(strings.Repeat("x", 80))
		}
	}
	type workspace struct {
		id   string
		fill func(plog.ResourceLogs)
	}
	for _, ids := range [][2]string{
		{testWorkspaceID, testOtherWorkspaceID}, {testOtherWorkspaceID, testWorkspaceID},
	} {
		first, second := workspace{ids[0], growing}, workspace{ids[1], ordinary}
		for _, order := range [][]workspace{{first, second}, {second, first}} {
			logs := plog.NewLogs()
			var sizes []int64
			for _, one := range order {
				alone := plog.NewLogs()
				resource := alone.ResourceLogs().AppendEmpty()
				one.fill(resource)
				resource.Resource().Attributes().PutStr(workspaceAttribute, one.id)
				sizes = append(sizes, logsCost(t, alone).expanded)
				resource.CopyTo(logs.ResourceLogs().AppendEmpty())
			}
			if order[0].id == second.id {
				slices.Reverse(sizes)
			}
			if sizes[0] >= sizes[1] || sizes[0]+sizes[1] <= limit {
				t.Fatalf("workspaces of %d bytes do not test the order", sizes)
			}
			body, err := plogotlp.NewExportRequestFromLogs(logs).MarshalProto()
			if err != nil {
				t.Fatal(err)
			}
			rest, _, dropped, err := limitRows(logsMessage(), body, limit)
			if err != nil {
				t.Fatal(err)
			}
			kept := fieldValues(rest, 1)
			if dropped != 4000 || len(kept) != 1 || encodedWorkspace(kept[0]) != second.id {
				t.Errorf("dropped %d records and kept %d resources, want 4000 and 1", dropped, len(kept))
			}
		}
	}
}

// TestASpanRowLeavesOutScopeAttributes counts them once for the decoded request.
func TestASpanRowLeavesOutScopeAttributes(t *testing.T) {
	traces := ptrace.NewTraces()
	scope := traces.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty()
	for range testElements {
		scope.Spans().AppendEmpty()
	}
	measured := func() cost {
		return requestCost(t, tracesMessage(), ptraceotlp.NewExportRequestFromTraces(traces))
	}
	before := measured()
	scope.Scope().Attributes().PutStr("text", sharedText())
	after := measured()
	decoded := after.own - before.own
	if decoded < testSharedBytes {
		t.Errorf("the decoded request costs %d bytes more, want at least %d", decoded, testSharedBytes)
	}
	if rows := after.expanded - before.expanded; rows != decoded {
		t.Errorf("the rows cost %d bytes more, want %d", rows, decoded)
	}
}

// addRecords gives the workspace records long log records.
func addRecords(logs plog.Logs, workspaceID string, records int) {
	resource := logs.ResourceLogs().AppendEmpty()
	resource.Resource().Attributes().PutStr(workspaceAttribute, workspaceID)
	scope := resource.ScopeLogs().AppendEmpty()
	for range records {
		record := scope.LogRecords().AppendEmpty()
		record.SetTimestamp(pcommon.NewTimestampFromTime(time.Now()))
		record.Body().SetStr(sharedText())
	}
}

func postLogs(t *testing.T, service *Service, cp *controlPlane, logs plog.Logs) *httptest.ResponseRecorder {
	t.Helper()
	body, err := plogotlp.NewExportRequestFromLogs(logs).MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	return post(t, service, cp.bearer(), protobufContentType, "", body)
}

func requireRejected(t *testing.T, response *httptest.ResponseRecorder, want int64) {
	t.Helper()
	decoded := plogotlp.NewExportResponse()
	if err := decoded.UnmarshalProto(response.Body.Bytes()); err != nil {
		t.Fatal(err)
	}
	if got := decoded.PartialSuccess().RejectedLogRecords(); response.Code != http.StatusOK || got != want {
		t.Fatalf("answer = %d with %d records rejected, want 200 with %d", response.Code, got, want)
	}
	message := decoded.PartialSuccess().ErrorMessage()
	if want > 0 && !strings.Contains(message, string(rejectTooLarge)) {
		t.Fatalf("message = %q, want the reason %s", message, rejectTooLarge)
	}
}

func TestARequestAtTheExpandedLimitIsStoredAndOneByteMoreIsDropped(t *testing.T) {
	service, recorder, cp := newTestService(t, nil)
	logs := plog.NewLogs()
	addRecords(logs, testWorkspaceID, 1)

	requireRejected(t, postLogs(t, service, cp, logs), 0)
	size := logsCost(t, logs).expanded

	service.maxExpandedBytes = size
	service.budget.writing = semaphore.NewWeighted(size)
	requireRejected(t, postLogs(t, service, cp, logs), 0)

	service.maxExpandedBytes = size - 1
	requireRejected(t, postLogs(t, service, cp, logs), 1)
	if got := len(recorder.received); got != 2 {
		t.Fatalf("stored %d requests, want 2", got)
	}
}

func TestTheWorkspaceThatGrowsTheMostIsDropped(t *testing.T) {
	const large, small = 5, 2
	cp := newPlacedControlPlane(t)
	cp.Place(testOtherWorkspaceID, time.Now().Add(-testPlacedFor), time.Time{})
	captured := &capturingConsumers{}
	service, reader := newMeteredService(captured.consumers(t), cp)
	service.maxExpandedBytes = 4 * (testSharedBytes + recordCost)
	admission, err := service.gate.Admit(t.Context(), cp.bearer())
	if err != nil {
		t.Fatal(err)
	}
	now := pcommon.NewTimestampFromTime(time.Now())
	records := map[string]int{testOtherWorkspaceID: large, testWorkspaceID: small}
	share := func(resource pcommon.Resource, workspace string) {
		resource.Attributes().PutStr(workspaceAttribute, workspace)
		resource.Attributes().PutStr("shared", sharedText())
	}
	logs, traces, metrics := plog.NewLogs(), ptrace.NewTraces(), pmetric.NewMetrics()
	for workspace, count := range records {
		resourceLogs, spans, points := logs.ResourceLogs().AppendEmpty(), traces.ResourceSpans().AppendEmpty(),
			metrics.ResourceMetrics().AppendEmpty()
		share(resourceLogs.Resource(), workspace)
		share(spans.Resource(), workspace)
		share(points.Resource(), workspace)
		scopeLogs, scopeSpans := resourceLogs.ScopeLogs().AppendEmpty(), spans.ScopeSpans().AppendEmpty()
		gauge := points.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty().SetEmptyGauge()
		for range count {
			scopeLogs.LogRecords().AppendEmpty().SetTimestamp(now)
			scopeSpans.Spans().AppendEmpty().SetStartTimestamp(now)
			gauge.DataPoints().AppendEmpty().SetTimestamp(now)
		}
	}

	logsResponse, err := exportRequest(
		t.Context(),
		service,
		service.logsSignal(),
		admission,
		plogotlp.NewExportRequestFromLogs(logs),
	)
	if err != nil || logsResponse.PartialSuccess().RejectedLogRecords() != large {
		t.Fatalf("logs answer = %v, %v", logsResponse.PartialSuccess(), err)
	}
	tracesResponse, err := exportRequest(
		t.Context(),
		service,
		service.tracesSignal(),
		admission,
		ptraceotlp.NewExportRequestFromTraces(traces),
	)
	if err != nil || tracesResponse.PartialSuccess().RejectedSpans() != large {
		t.Fatalf("traces answer = %v, %v", tracesResponse.PartialSuccess(), err)
	}
	metricsResponse, err := exportRequest(
		t.Context(),
		service,
		service.metricsSignal(),
		admission,
		pmetricotlp.NewExportRequestFromMetrics(metrics),
	)
	if err != nil || metricsResponse.PartialSuccess().RejectedDataPoints() != large {
		t.Fatalf("metrics answer = %v, %v", metricsResponse.PartialSuccess(), err)
	}
	stored := []int{
		captured.logs[0].LogRecordCount(), captured.traces[0].SpanCount(), captured.metrics[0].DataPointCount(),
	}
	for signal, got := range stored {
		if got != small {
			t.Fatalf("stored records = %v, want %d of signal %d", stored, small, signal)
		}
	}
	if got := workspaceOf(captured.logs[0].ResourceLogs().At(0).Resource()); got != testWorkspaceID {
		t.Fatalf("stored workspace = %s, want %s", got, testWorkspaceID)
	}
	if got := counterValue(t, reader, rejectedMetric, senderKey.String(testClusterID),
		attribute.String(reasonKey, string(rejectTooLarge))); got != 3*large {
		t.Fatalf("%s = %d, want %d", rejectedMetric, got, 3*large)
	}
}

func testBudgetOf(size int64) (*budget, *semaphore.Weighted) {
	return &budget{maxWait: time.Second}, semaphore.NewWeighted(size)
}

func TestRequestsTakeTheBudgetInOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, writing := testBudgetOf(testBudget)
		release, err := b.take(t.Context(), writing, testBudget)
		if err != nil {
			t.Fatal(err)
		}
		order := make(chan int64, 2)
		// The second would fit beside a smaller one, and still waits behind the first.
		for _, size := range []int64{testBudget, 1} {
			go func() {
				finish, takeErr := b.take(t.Context(), writing, size)
				if takeErr != nil {
					t.Error(takeErr)
					return
				}
				order <- size
				finish()
			}()
			synctest.Wait()
		}
		release()
		if first, second := <-order, <-order; first != testBudget || second != 1 {
			t.Fatalf("order = %d, %d, want %d, 1", first, second, testBudget)
		}
	})
}

func TestARequestThatWaitsInVainIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cancel bool
		after  time.Duration
	}{
		{name: "past the longest wait", after: time.Second},
		{name: "its sender disconnects", cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, writing := testBudgetOf(testBudget)
				release, err := b.take(t.Context(), writing, testBudget)
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				started, refused := time.Now(), make(chan error)
				go func() {
					_, err := b.take(ctx, writing, 1)
					refused <- err
				}()
				if tc.cancel {
					synctest.Wait()
					cancel()
				}
				if err := <-refused; !errors.Is(err, errBusy) || time.Since(started) != tc.after {
					t.Fatalf("refused with %v after %s, want %v after %s", err, time.Since(started), errBusy, tc.after)
				}
				release()
				if !writing.TryAcquire(testBudget) {
					t.Fatal("the refused request still holds bytes")
				}
			})
		})
	}
}

func TestABusyProxyAsksTheSenderToRetry(t *testing.T) {
	for _, tc := range []struct {
		name string
		full func(*budget) (*semaphore.Weighted, int64)
	}{
		{"reading", func(b *budget) (*semaphore.Weighted, int64) { return b.reading, testMaxReading }},
		{"decoded", func(b *budget) (*semaphore.Weighted, int64) { return b.decoded, testMaxExpandedBytes }},
		{"writing", func(b *budget) (*semaphore.Weighted, int64) { return b.writing, testMaxExpandedBytes }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, reader, cp := newLogsService(t, nil)
			service.budget.maxWait = time.Millisecond
			part, size := tc.full(&service.budget)
			if !part.TryAcquire(size) {
				t.Fatal("the budget is in use")
			}
			response := post(t, service, cp.bearer(), protobufContentType, "", protoBody(t))
			if response.Code != http.StatusServiceUnavailable || response.Header().Get(retryAfterHeader) == "" {
				t.Fatalf("answer = %d, %v, want a retryable 503", response.Code, response.Header())
			}
			if got := counterValue(t, reader, failedMetric, attribute.String(reasonKey, "busy")); got != 1 {
				t.Fatalf("%s = %d, want 1", failedMetric, got)
			}
			part.Release(size)
			requireIdle(t, service)
		})
	}
}

func requireIdle(t *testing.T, service *Service) {
	t.Helper()
	b := &service.budget
	reading, decoded := b.reading.TryAcquire(testMaxReading), b.decoded.TryAcquire(testMaxExpandedBytes)
	if writing := b.writing.TryAcquire(testMaxExpandedBytes); !reading || !decoded || !writing {
		t.Fatalf("free after the request: reading %t, decoded %t, writing %t", reading, decoded, writing)
	}
}

func TestARequestWithNothingLeftIsAnsweredWhileWritesAreWaiting(t *testing.T) {
	service, _, cp := newTestService(t, nil)
	service.maxExpandedBytes = testSharedBytes
	if !service.budget.writing.TryAcquire(testMaxExpandedBytes) {
		t.Fatal("the budget is in use")
	}
	logs := plog.NewLogs()
	addRecords(logs, testWorkspaceID, 1)
	requireRejected(t, postLogs(t, service, cp, logs), 1)
}

func TestTheBudgetIsReturnedWhenAWritePanics(t *testing.T) {
	service, _, cp := newTestService(t, nil)
	logs, err := consumer.NewLogs(func(context.Context, plog.Logs) error {
		if service.budget.writing.TryAcquire(testMaxExpandedBytes) {
			t.Error("the write holds no bytes")
		}
		panic(errStorageDown)
	})
	if err != nil {
		t.Fatal(err)
	}
	service.consumers.Logs = logs
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the write did not panic")
			}
		}()
		post(t, service, cp.bearer(), protobufContentType, "", protoBody(t))
	}()
	if !service.budget.writing.TryAcquire(testMaxExpandedBytes) {
		t.Fatal("the budget still holds bytes")
	}
}

type panickingRequest struct{ plogotlp.ExportRequest }

func (panickingRequest) UnmarshalProto([]byte) error { panic(errStorageDown) }

func TestTheBudgetIsReturnedWhenDecodingPanics(t *testing.T) {
	service, _, _ := newTestService(t, nil)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the decoder did not panic")
			}
		}()
		read := func() ([]byte, error) { return protoBody(t), nil }
		if _, _, _, err := receive(t.Context(), service, logsMessage(), read, panickingRequest{}); err != nil {
			t.Error(err)
		}
	}()
	requireIdle(t, service)
}

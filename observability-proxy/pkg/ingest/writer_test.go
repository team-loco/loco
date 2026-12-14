package ingest

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/clickhouseexporter"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/zap/zaptest"
)

const (
	neverFlush     = time.Hour
	testWaitLimit  = 10 * time.Second
	queueSizeGauge = "otelcol_exporter_queue_size"
)

var errInsertFailed = errors.New("insert failed")

// recordingInsert stands in for the ClickHouse insert: it records each insert's record count and
// fails with err.
type recordingInsert struct {
	mu      sync.Mutex
	inserts []int
	err     error
}

func (r *recordingInsert) push(_ context.Context, logs plog.Logs) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.inserts = append(r.inserts, logs.LogRecordCount())
	return r.err
}

func (r *recordingInsert) recorded() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int(nil), r.inserts...)
}

func groupCommitConfig(flush time.Duration, batchItems int64) Config {
	return Config{FlushInterval: flush, BatchItems: batchItems, MaxQueuedBytes: 1 << 20, InsertWorkers: 2}
}

// startGroupCommit starts a logs exporter with the writer's group commit in front of push.
func startGroupCommit(
	t *testing.T,
	cfg Config,
	push func(context.Context, plog.Logs) error,
	meters metric.MeterProvider,
) exporter.Logs {
	t.Helper()
	telemetry := component.TelemetrySettings{
		Logger:         zaptest.NewLogger(t),
		TracerProvider: tracenoop.NewTracerProvider(),
		MeterProvider:  meters,
		Resource:       pcommon.NewResource(),
	}
	settings := exporter.Settings{ID: component.MustNewID("groupcommit"), TelemetrySettings: telemetry}
	logs, err := exporterhelper.NewLogs(t.Context(), settings, &cfg, push,
		exporterhelper.WithQueue(configoptional.Some(groupCommit(cfg))))
	if err != nil {
		t.Fatal(err)
	}
	if err := logs.Start(t.Context(), host{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := logs.Shutdown(context.Background()); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	})
	return logs
}

func oneLogRecord() plog.Logs {
	logs := plog.NewLogs()
	record := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	record.Body().SetStr(testIngestedLogBody)
	return logs
}

// consumeConcurrently sends requests one-record requests at once and returns each one's result.
func consumeConcurrently(t *testing.T, logs exporter.Logs, requests int) []error {
	t.Helper()
	results := make([]error, requests)
	var wg sync.WaitGroup
	for i := range requests {
		wg.Go(func() { results[i] = logs.ConsumeLogs(t.Context(), oneLogRecord()) })
	}
	wg.Wait()
	return results
}

func TestTheClickHouseExporterRunsTheGroupCommit(t *testing.T) {
	cfg := groupCommitConfig(neverFlush, 1000)
	exporterCfg, err := exporterConfig(clickhouseexporter.NewFactory(), Config{
		DSN: "clickhouse://127.0.0.1:9000", Database: "otel", Timeout: time.Second, DialTimeout: time.Second,
		FlushInterval: cfg.FlushInterval, BatchItems: cfg.BatchItems,
		MaxQueuedBytes: cfg.MaxQueuedBytes, InsertWorkers: cfg.InsertWorkers,
	})
	if err != nil {
		t.Fatal(err)
	}
	queue := exporterCfg.QueueSettings.Get()
	if queue == nil || !queue.WaitForResult || queue.BlockOnOverflow || !queue.Batch.HasValue() {
		t.Fatalf("queue = %+v, want batches whose callers wait for the insert", queue)
	}
	if queue.NumConsumers != cfg.InsertWorkers || queue.QueueSize != cfg.MaxQueuedBytes {
		t.Fatalf("workers, queued bytes = %d, %d, want %d, %d",
			queue.NumConsumers, queue.QueueSize, cfg.InsertWorkers, cfg.MaxQueuedBytes)
	}
	// The exporter sizes its connection pool from the workers unless the DSN names a size.
	if _, ok := exporterCfg.ConnectionParams["max_open_conns"]; ok {
		t.Fatalf("connection params %v set max_open_conns", exporterCfg.ConnectionParams)
	}
}

func TestConcurrentRequestsShareOneInsert(t *testing.T) {
	const requests = 5
	insert := &recordingInsert{}
	logs := startGroupCommit(t, groupCommitConfig(neverFlush, requests), insert.push, metricnoop.NewMeterProvider())

	for i, err := range consumeConcurrently(t, logs, requests) {
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	if got := insert.recorded(); len(got) != 1 || got[0] != requests {
		t.Fatalf("inserts = %v, want one insert of %d records", got, requests)
	}
}

func TestEveryRequestInAFailedInsertGetsItsError(t *testing.T) {
	const requests = 3
	insert := &recordingInsert{err: errInsertFailed}
	logs := startGroupCommit(t, groupCommitConfig(neverFlush, requests), insert.push, metricnoop.NewMeterProvider())

	for i, err := range consumeConcurrently(t, logs, requests) {
		if !errors.Is(err, errInsertFailed) {
			t.Fatalf("request %d error = %v, want %v", i, err, errInsertFailed)
		}
		if status, _, public := publicError(
			err,
		); status != http.StatusServiceUnavailable ||
			!errors.Is(public, errStorageUnavailable) {
			t.Fatalf("request %d answer = %d %v, want a retryable %d", i, status, public, http.StatusServiceUnavailable)
		}
	}
	if got := insert.recorded(); len(got) != 1 {
		t.Fatalf("inserts = %v, want one shared insert", got)
	}
}

func TestASmallBatchIsInsertedAfterTheFlushInterval(t *testing.T) {
	const flush = 50 * time.Millisecond
	insert := &recordingInsert{}
	logs := startGroupCommit(t, groupCommitConfig(flush, 1000), insert.push, metricnoop.NewMeterProvider())

	started := time.Now()
	if err := logs.ConsumeLogs(t.Context(), oneLogRecord()); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(started); waited < flush {
		t.Fatalf("answered after %s, before the %s flush interval", waited, flush)
	}
	if got := insert.recorded(); len(got) != 1 || got[0] != 1 {
		t.Fatalf("inserts = %v, want one insert of 1 record", got)
	}
}

func TestAFullQueueRefusesWithARetryableError(t *testing.T) {
	request := oneLogRecord()
	release := make(chan struct{})
	pushed := make(chan struct{}, 1)
	push := func(context.Context, plog.Logs) error {
		pushed <- struct{}{}
		<-release
		return nil
	}
	cfg := groupCommitConfig(neverFlush, 1)
	cfg.MaxQueuedBytes = int64((&plog.ProtoMarshaler{}).LogsSize(request))
	logs := startGroupCommit(t, cfg, push, metricnoop.NewMeterProvider())

	first := make(chan error, 1)
	go func() { first <- logs.ConsumeLogs(t.Context(), request) }()
	<-pushed

	err := logs.ConsumeLogs(t.Context(), oneLogRecord())
	if !errors.Is(err, exporterhelper.ErrQueueIsFull) || consumererror.IsPermanent(err) {
		t.Fatalf("error = %v, want a retryable %v", err, exporterhelper.ErrQueueIsFull)
	}
	if status, _, public := publicError(
		err,
	); status != http.StatusServiceUnavailable ||
		!errors.Is(public, errStorageUnavailable) {
		t.Fatalf("answer = %d %v, want a retryable %d", status, public, http.StatusServiceUnavailable)
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatalf("queued request: %v", err)
	}
}

func TestShutdownInsertsPendingRequests(t *testing.T) {
	insert := &recordingInsert{}
	reader := sdkmetric.NewManualReader()
	meters := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	logs := startGroupCommit(t, groupCommitConfig(neverFlush, 1000), insert.push, meters)

	result := make(chan error, 1)
	go func() { result <- logs.ConsumeLogs(t.Context(), oneLogRecord()) }()
	waitForQueuedBytes(t, reader)
	if err := logs.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatalf("pending request: %v", err)
	}
	if got := insert.recorded(); len(got) != 1 || got[0] != 1 {
		t.Fatalf("inserts = %v, want the pending record inserted on shutdown", got)
	}
}

// waitForQueuedBytes waits until the exporter reports a request held in its queue.
func waitForQueuedBytes(t *testing.T, reader *sdkmetric.ManualReader) {
	t.Helper()
	deadline := time.Now().Add(testWaitLimit)
	for time.Now().Before(deadline) {
		if queuedBytes(t, reader) > 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("request never reached the queue")
}

func queuedBytes(t *testing.T, reader *sdkmetric.ManualReader) int64 {
	t.Helper()
	var collected metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &collected); err != nil {
		t.Fatal(err)
	}
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			gauge, ok := m.Data.(metricdata.Gauge[int64])
			if !ok || m.Name != queueSizeGauge {
				continue
			}
			for _, point := range gauge.DataPoints {
				return point.Value
			}
		}
	}
	return 0
}

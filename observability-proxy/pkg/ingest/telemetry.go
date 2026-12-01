package ingest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const (
	MeterName = "github.com/team-loco/loco/observability-proxy"

	recordsMetric       = "loco.ingest.records"
	bytesMetric         = "loco.ingest.bytes"
	rejectedMetric      = "loco.ingest.rejected_records"
	failedMetric        = "loco.ingest.failed_requests"
	insertDuration      = "loco.ingest.insert.duration"
	insertErrorsMetric  = "loco.ingest.insert.errors"
	sinceReceivedMetric = "loco.ingest.since_last_received"

	signalKey = "signal"
	reasonKey = "reason"
	statusKey = "http.response.status_code"
)

// senderKey names the sending cluster on each data point; the resource's loco.cluster.id names the proxy's own.
var senderKey = attribute.Key(clusterAttribute)

// failureReasons names each public error a refused request gets.
var failureReasons = map[error]string{
	ErrUnauthenticated:        "unauthenticated",
	ErrClusterRevoked:         "cluster_revoked",
	ErrTokenExpired:           "token_expired",
	ErrAuthUnavailable:        "auth_unavailable",
	errRequestTooLarge:        "too_large",
	errInvalidRequest:         "invalid",
	errStorageUnavailable:     "storage_unavailable",
	errUnsupportedContentType: "unsupported_content_type",
}

// Telemetry records what the proxy accepts, refuses and stores, by the cluster that sent it.
type Telemetry struct {
	records      metric.Int64Counter
	bytes        metric.Int64Counter
	rejected     metric.Int64Counter
	failed       metric.Int64Counter
	insert       metric.Float64Histogram
	insertErrors metric.Int64Counter

	mu       sync.Mutex
	received map[string]time.Time
}

// NewTelemetry creates the proxy's instruments on meter.
func NewTelemetry(meter metric.Meter) (*Telemetry, error) {
	t := &Telemetry{received: map[string]time.Time{}}
	var errs [6]error
	t.records, errs[0] = meter.Int64Counter(recordsMetric, metric.WithUnit("{record}"),
		metric.WithDescription("Records written, by signal and sending cluster."))
	t.bytes, errs[1] = meter.Int64Counter(bytesMetric, metric.WithUnit("By"),
		metric.WithDescription("Protobuf bytes of the records written, by signal and sending cluster."))
	t.rejected, errs[2] = meter.Int64Counter(rejectedMetric, metric.WithUnit("{record}"),
		metric.WithDescription("Records dropped because the sending cluster may not write them to their tenant."))
	t.failed, errs[3] = meter.Int64Counter(failedMetric, metric.WithUnit("{request}"),
		metric.WithDescription("Export requests refused, by reason and HTTP status."))
	t.insert, errs[4] = meter.Float64Histogram(insertDuration, metric.WithUnit("s"),
		metric.WithDescription("Time to write one export request's records to ClickHouse."))
	t.insertErrors, errs[5] = meter.Int64Counter(insertErrorsMetric, metric.WithUnit("{request}"),
		metric.WithDescription("Export requests whose ClickHouse write failed."))
	_, err := meter.Float64ObservableGauge(sinceReceivedMetric, metric.WithUnit("s"),
		metric.WithDescription("Seconds since this replica last accepted an export from the cluster."),
		metric.WithFloat64Callback(t.observeSinceReceived))
	if err = errors.Join(append(errs[:], err)...); err != nil {
		return nil, fmt.Errorf("create ingest instruments: %w", err)
	}
	return t, nil
}

func (t *Telemetry) observeSinceReceived(_ context.Context, observer metric.Float64Observer) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	for cluster, at := range t.received {
		observer.Observe(time.Since(at).Seconds(), metric.WithAttributes(senderKey.String(cluster)))
	}
	return nil
}

func (t *Telemetry) accepted(ctx context.Context, cluster, signal string, records, bytes int) {
	t.mu.Lock()
	t.received[cluster] = time.Now()
	t.mu.Unlock()
	attrs := metric.WithAttributes(senderKey.String(cluster), attribute.String(signalKey, signal))
	t.records.Add(ctx, int64(records), attrs)
	t.bytes.Add(ctx, int64(bytes), attrs)
}

func (t *Telemetry) inserted(ctx context.Context, cluster, signal string, started time.Time, err error) {
	attrs := metric.WithAttributes(senderKey.String(cluster), attribute.String(signalKey, signal))
	t.insert.Record(ctx, time.Since(started).Seconds(), attrs)
	if err != nil {
		t.insertErrors.Add(ctx, 1, attrs)
	}
}

func (t *Telemetry) rejectedRecords(ctx context.Context, cluster string, counts map[verdict]int64) {
	for reason, count := range counts {
		attrs := metric.WithAttributes(senderKey.String(cluster), attribute.String(reasonKey, string(reason)))
		t.rejected.Add(ctx, count, attrs)
	}
}

// refused counts a failed request; cluster is empty when the request failed before admission.
func (t *Telemetry) refused(ctx context.Context, cluster string, httpStatus int, public error) {
	t.failed.Add(ctx, 1, metric.WithAttributes(senderKey.String(cluster),
		attribute.String(reasonKey, failureReasons[public]), attribute.Int(statusKey, httpStatus)))
}

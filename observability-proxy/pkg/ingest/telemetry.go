package ingest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const (
	MeterName = "github.com/team-loco/loco/observability-proxy"

	recordsMetric      = "loco.ingest.records"
	bytesMetric        = "loco.ingest.bytes"
	rejectedMetric     = "loco.ingest.rejected_records"
	failedMetric       = "loco.ingest.failed_requests"
	writeDuration      = "loco.ingest.write.duration"
	insertErrorsMetric = "loco.ingest.insert.errors"

	signalKey = "signal"
	reasonKey = "reason"
)

// insertBuckets spans a ClickHouse write from a few milliseconds to the ingest timeout.
var insertBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// senderKey names the sending cluster on each data point; the resource's loco.cluster.id names the proxy's own.
var senderKey = attribute.Key(clusterAttribute)

// failureReasons names each public error a refused request gets; each maps to one HTTP status.
var failureReasons = map[error]string{
	ErrUnauthenticated:        "unauthenticated",
	ErrClusterRevoked:         "cluster_revoked",
	ErrTokenExpired:           "token_expired",
	ErrAuthUnavailable:        "auth_unavailable",
	errRequestTooLarge:        "too_large",
	errInvalidRequest:         "invalid",
	errStorageUnavailable:     "storage_unavailable",
	errBusy:                   "busy",
	errBodyTimeout:            "body_timeout",
	errUnsupportedContentType: "unsupported_content_type",
}

// Telemetry records what the proxy accepts, refuses and stores, by the cluster that sent it.
type Telemetry struct {
	records      metric.Int64Counter
	bytes        metric.Int64Counter
	rejected     metric.Int64Counter
	failed       metric.Int64Counter
	write        metric.Float64Histogram
	insertErrors metric.Int64Counter
}

// NewTelemetry creates the proxy's instruments on meter.
func NewTelemetry(meter metric.Meter) (*Telemetry, error) {
	var t Telemetry
	var errs [6]error
	t.records, errs[0] = meter.Int64Counter(recordsMetric, metric.WithUnit("{record}"),
		metric.WithDescription("Records written, by signal and sending cluster."))
	t.bytes, errs[1] = meter.Int64Counter(bytesMetric, metric.WithUnit("By"),
		metric.WithDescription("Protobuf bytes of the records written, by signal and sending cluster."))
	t.rejected, errs[2] = meter.Int64Counter(rejectedMetric, metric.WithUnit("{record}"),
		metric.WithDescription("Records dropped at ingest, by reason and sending cluster."))
	t.failed, errs[3] = meter.Int64Counter(failedMetric, metric.WithUnit("{request}"),
		metric.WithDescription("Export requests refused, by reason."))
	t.write, errs[4] = meter.Float64Histogram(writeDuration, metric.WithUnit("s"),
		metric.WithDescription("Time from handing one export request's records to the writer until "+
			"the ClickHouse insert holding them finished, the wait for its batch included."),
		metric.WithExplicitBucketBoundaries(insertBuckets...))
	t.insertErrors, errs[5] = meter.Int64Counter(insertErrorsMetric, metric.WithUnit("{request}"),
		metric.WithDescription("Export requests whose ClickHouse write failed."))
	if err := errors.Join(errs[:]...); err != nil {
		return nil, fmt.Errorf("create ingest instruments: %w", err)
	}
	return &t, nil
}

func (t *Telemetry) accepted(ctx context.Context, cluster, signal string, records, bytes int) {
	attrs := metric.WithAttributes(senderKey.String(cluster), attribute.String(signalKey, signal))
	t.records.Add(ctx, int64(records), attrs)
	t.bytes.Add(ctx, int64(bytes), attrs)
}

func (t *Telemetry) written(ctx context.Context, cluster, signal string, started time.Time, err error) {
	attrs := metric.WithAttributes(senderKey.String(cluster), attribute.String(signalKey, signal))
	t.write.Record(ctx, time.Since(started).Seconds(), attrs)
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

// refused counts a failed request from cluster, unverifiedSender when no token named one.
func (t *Telemetry) refused(ctx context.Context, cluster string, public error) {
	attrs := metric.WithAttributes(senderKey.String(cluster), attribute.String(reasonKey, failureReasons[public]))
	t.failed.Add(ctx, 1, attrs)
}

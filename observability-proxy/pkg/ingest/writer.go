package ingest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/clickhouseexporter"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/otel/metric"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/zap"
)

const (
	buildCommand      = "loco-obs-proxy"
	compression       = "lz4"
	dialTimeoutParam  = "dial_timeout"
	connLifetimeParam = "conn_max_lifetime"
	connLifetime      = "100ms"
)

var (
	errExporterConfig = errors.New("clickhouse exporter returned an unexpected config type")
	errWriterClosed   = errors.New("telemetry writer closed")
)

type Config struct {
	DSN         string
	Database    string
	Timeout     time.Duration
	DialTimeout time.Duration
	Version     string
	// FlushInterval is the longest a request waits for others to join its insert.
	FlushInterval time.Duration
	// BatchItems is the record count that flushes an insert before FlushInterval.
	BatchItems int64
	// MaxQueuedBytes caps the protobuf bytes waiting or inserting per signal; a request past it is
	// refused with a retryable error.
	MaxQueuedBytes int64
	// InsertWorkers is the number of concurrent inserts per signal. The exporter opens one
	// connection per worker, and one per worker and metric table for metrics.
	InsertWorkers int
}

// Writer inserts records into ClickHouse. Once shut down it refuses records with errWriterClosed.
type Writer struct {
	logs    exporter.Logs
	traces  exporter.Traces
	metrics exporter.Metrics
	tables  []string

	// mu is held for reading by every write and for writing by Shutdown, which waits out the
	// writes in flight.
	mu     sync.RWMutex
	closed bool
}

type host struct{}

func (host) GetExtensions() map[component.ID]component.Component {
	return nil
}

func exporterConfig(factory exporter.Factory, cfg Config) (*clickhouseexporter.Config, error) {
	exporterCfg, ok := factory.CreateDefaultConfig().(*clickhouseexporter.Config)
	if !ok {
		return nil, errExporterConfig
	}
	exporterCfg.Endpoint = cfg.DSN
	exporterCfg.Database = cfg.Database
	exporterCfg.CreateSchema = false
	exporterCfg.AsyncInsert = true
	exporterCfg.Compress = compression
	exporterCfg.ConnectionParams = map[string]string{
		dialTimeoutParam: cfg.DialTimeout.String(),
		// A connection keeps buffers as large as its largest insert, so each insert opens its own.
		connLifetimeParam: connLifetime,
	}
	exporterCfg.TimeoutSettings.Timeout = cfg.Timeout
	queue := groupCommit(cfg)
	if err := queue.Validate(); err != nil {
		return nil, fmt.Errorf("validate group commit config: %w", err)
	}
	exporterCfg.QueueSettings = configoptional.Some(queue)
	exporterCfg.BackOffConfig.Enabled = false
	if err := exporterCfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate clickhouse exporter config: %w", err)
	}
	return exporterCfg, nil
}

// groupCommit joins concurrent requests of one signal into one insert and answers each request
// only once the insert holding its records finished, with that insert's error.
func groupCommit(cfg Config) exporterhelper.QueueBatchConfig {
	return exporterhelper.QueueBatchConfig{
		WaitForResult:   true,
		Sizer:           exporterhelper.RequestSizerTypeBytes,
		QueueSize:       cfg.MaxQueuedBytes,
		BlockOnOverflow: false,
		NumConsumers:    cfg.InsertWorkers,
		Batch: configoptional.Some(exporterhelper.BatchConfig{
			FlushTimeout: cfg.FlushInterval,
			Sizer:        exporterhelper.RequestSizerTypeItems,
			MinSize:      cfg.BatchItems,
			Partition:    exporterhelper.NewDefaultPartitionConfig(),
		}),
	}
}

func NewWriter(ctx context.Context, cfg Config, logger *zap.Logger, meters metric.MeterProvider) (*Writer, error) {
	factory := clickhouseexporter.NewFactory()
	exporterCfg, err := exporterConfig(factory, cfg)
	if err != nil {
		return nil, err
	}
	telemetry := component.TelemetrySettings{
		Logger:         logger,
		TracerProvider: tracenoop.NewTracerProvider(),
		MeterProvider:  meters,
		Resource:       pcommon.NewResource(),
	}
	settings := exporter.Settings{
		ID:                component.NewID(factory.Type()),
		TelemetrySettings: telemetry,
		BuildInfo:         component.BuildInfo{Command: buildCommand, Version: cfg.Version},
	}
	logs, err := factory.CreateLogs(ctx, settings, exporterCfg)
	if err != nil {
		return nil, fmt.Errorf("create logs exporter: %w", err)
	}
	traces, err := factory.CreateTraces(ctx, settings, exporterCfg)
	if err != nil {
		return nil, fmt.Errorf("create traces exporter: %w", err)
	}
	metrics, err := factory.CreateMetrics(ctx, settings, exporterCfg)
	if err != nil {
		return nil, fmt.Errorf("create metrics exporter: %w", err)
	}
	tables := []string{
		exporterCfg.LogsTableName,
		exporterCfg.TracesTableName,
		exporterCfg.MetricsTables.Gauge.Name,
		exporterCfg.MetricsTables.Sum.Name,
		exporterCfg.MetricsTables.Summary.Name,
		exporterCfg.MetricsTables.Histogram.Name,
		exporterCfg.MetricsTables.ExponentialHistogram.Name,
	}
	return &Writer{logs: logs, traces: traces, metrics: metrics, tables: tables}, nil
}

func (w *Writer) Tables() []string {
	return w.tables
}

func (w *Writer) Consumers() Consumers {
	return Consumers{Logs: w, Traces: w, Metrics: w}
}

func (*Writer) Capabilities() consumer.Capabilities {
	return consumer.Capabilities{MutatesData: true}
}

func (w *Writer) ConsumeLogs(ctx context.Context, logs plog.Logs) error {
	return w.whileOpen(func() error { return w.logs.ConsumeLogs(ctx, logs) })
}

func (w *Writer) ConsumeTraces(ctx context.Context, traces ptrace.Traces) error {
	return w.whileOpen(func() error { return w.traces.ConsumeTraces(ctx, traces) })
}

func (w *Writer) ConsumeMetrics(ctx context.Context, metrics pmetric.Metrics) error {
	return w.whileOpen(func() error { return w.metrics.ConsumeMetrics(ctx, metrics) })
}

func (w *Writer) whileOpen(write func() error) error {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed {
		return errWriterClosed
	}
	return write()
}

func (w *Writer) Start(ctx context.Context) error {
	for _, exp := range []component.Component{w.logs, w.traces, w.metrics} {
		if err := exp.Start(ctx, host{}); err != nil {
			return fmt.Errorf("start clickhouse exporter: %w", err)
		}
	}
	return nil
}

// Shutdown waits for the writes in flight, inserts what they queued and closes the exporters.
func (w *Writer) Shutdown(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	var err error
	for _, exp := range []component.Component{w.logs, w.traces, w.metrics} {
		err = errors.Join(err, exp.Shutdown(ctx))
	}
	return err
}

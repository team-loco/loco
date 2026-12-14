package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"connectrpc.com/connect/v2/connecthttp"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/team-loco/loco/internal/buildinfo"
	"github.com/team-loco/loco/internal/clickhouse/migrationlock"
	"github.com/team-loco/loco/internal/contextcause"
	"github.com/team-loco/loco/internal/otelsetup"
	"github.com/team-loco/loco/observability-proxy/pkg/config"
)

const (
	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 30 * time.Second
	serversPerProxy   = 3
	serviceName       = "loco-obs-proxy"
)

var version string

type proxy struct {
	tracing *sdktrace.TracerProvider
	metrics *sdkmetric.MeterProvider
	server  *http.Server
	ingest  *ingestServer
}

type listeners struct {
	main     net.Listener
	otlpGRPC net.Listener
	otlpHTTP net.Listener
}

func newProxy(cfg *config.Config, lock *migrationlock.Lock, proxyVersion string) (*proxy, error) {
	var provider *sdkmetric.MeterProvider
	var meters metric.MeterProvider = noop.NewMeterProvider()
	if cfg.MetricsEnabled {
		var err error
		if provider, err = otelsetup.StartMetrics(context.Background(), serviceName, proxyVersion); err != nil {
			return nil, err
		}
		meters = provider
	}
	ingest, err := newIngestServer(cfg, lock, proxyVersion, meters)
	if err != nil {
		return nil, errors.Join(err, stopMetrics(provider))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if err := ingest.ready(r.Context()); err != nil {
			slog.WarnContext(r.Context(), "ingest readiness check failed", "error", err)
			http.Error(w, "ingest unavailable", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		fmt.Fprintln(w, "ok")
	})
	connecthttp.Mount(mux, ingest.purge)

	return &proxy{
		metrics: provider,
		server:  &http.Server{Handler: mux, ReadHeaderTimeout: readHeaderTimeout},
		ingest:  ingest,
	}, nil
}

func stopMetrics(provider *sdkmetric.MeterProvider) error {
	if provider == nil {
		return nil
	}
	return otelsetup.StopMetrics(provider)
}

func (p *proxy) close() {
	p.ingest.close()
}

func logStartup(logger *slog.Logger, cfg *config.Config, proxyVersion string) {
	logger.Info("starting observability proxy",
		"version", proxyVersion,
		"port", cfg.Port,
		"clickhouse_database", cfg.ClickHouseDB,
	)
}

func (p *proxy) shutdown() error {
	shutdownCtx, cancel := contextcause.WithTimeout(context.Background(), shutdownTimeout, "ingest server shutdown")
	defer cancel()
	var err error
	if p.tracing != nil {
		err = otelsetup.Stop(p.tracing)
		p.tracing = nil
	}
	// The final export of the proxy's own metrics may go to this proxy's own listeners.
	err = errors.Join(err, stopMetrics(p.metrics))
	p.metrics = nil
	err = errors.Join(err, p.ingest.shutdown(shutdownCtx))
	if shutdownErr := p.server.Shutdown(shutdownCtx); shutdownErr != nil {
		err = errors.Join(err, fmt.Errorf("shut down server: %w", shutdownErr))
	}
	return err
}

func (p *proxy) run(ctx context.Context, cfg *config.Config, ln listeners) error {
	if cfg.TracingEnabled {
		provider, err := otelsetup.StartErrorKeeping(ctx, serviceName, buildinfo.Version(version), cfg.IngestTraceRatio)
		if err != nil {
			return err
		}
		p.tracing = provider
	}
	serveErr := make(chan error, serversPerProxy)
	go func() {
		serveErr <- p.server.Serve(ln.main)
	}()
	slog.InfoContext(ctx, "server listening", "addr", ln.main.Addr().String())

	if err := p.ingest.start(ctx, cfg); err != nil {
		if shutdownErr := p.shutdown(); shutdownErr != nil {
			slog.ErrorContext(ctx, "server shutdown failed", "error", shutdownErr)
		}
		return err
	}
	p.ingest.serve(ctx, ln.otlpGRPC, ln.otlpHTTP, serveErr)

	select {
	case <-ctx.Done():
		slog.InfoContext(ctx, "shutdown signal received")
		if err := p.shutdown(); err != nil {
			return err
		}
		slog.InfoContext(ctx, "server shutdown completed gracefully")
		return nil
	case err := <-serveErr:
		if shutdownErr := p.shutdown(); shutdownErr != nil {
			slog.ErrorContext(ctx, "server shutdown failed", "error", shutdownErr)
		}
		return fmt.Errorf("serve: %w", err)
	}
}

func listen(ctx context.Context, port int) (net.Listener, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return nil, fmt.Errorf("listen on %d: %w", port, err)
	}
	return ln, nil
}

func openListeners(ctx context.Context, cfg *config.Config) (listeners, error) {
	var ln listeners
	var err error
	if ln.main, err = listen(ctx, cfg.Port); err != nil {
		return ln, err
	}
	if ln.otlpGRPC, err = listen(ctx, cfg.OTLPGRPCPort); err != nil {
		return ln, err
	}
	if ln.otlpHTTP, err = listen(ctx, cfg.OTLPHTTPPort); err != nil {
		return ln, err
	}
	return ln, nil
}

func main() {
	cfg := config.Load()

	logger := slog.New(
		otelsetup.LogHandler(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}), nil),
	)
	slog.SetDefault(logger)

	proxyVersion := buildinfo.Version(version)
	logStartup(logger, cfg, proxyVersion)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	lock := migrationlock.New(cfg.MigrationLock())
	p, err := newProxy(cfg, lock, proxyVersion)
	if err != nil {
		log.Fatal(err)
	}

	ln, err := openListeners(ctx, cfg)
	if err != nil {
		p.close()
		log.Fatal(err)
	}

	runErr := p.run(ctx, cfg, ln)
	p.close()
	if runErr != nil {
		slog.Error("observability proxy stopped", "error", runErr)
		os.Exit(1)
	}
}

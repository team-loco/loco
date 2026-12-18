package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"
	"github.com/riverqueue/rivercontrib/otelriver"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/team-loco/loco/api/purge"
	"github.com/team-loco/loco/api/service"
	"github.com/team-loco/loco/api/webhooks"
	"github.com/team-loco/loco/gen/go/loco/telemetry/v1/telemetryv1connect"
	"github.com/team-loco/loco/internal/ingesttoken"
	"github.com/team-loco/loco/internal/otelsetup"
)

// telemetry is the API's meter provider and store metrics exporter, each nil while turned off.
type telemetry struct {
	meter  *sdkmetric.MeterProvider
	stores *otelsetup.SharedMetrics
}

// riverMiddleware traces jobs through the global provider and measures them on the API's meter provider.
func (t telemetry) riverMiddleware() *otelriver.Middleware {
	cfg := &otelriver.MiddlewareConfig{}
	if t.meter != nil {
		cfg.MeterProvider = t.meter
	}
	return otelriver.NewMiddleware(cfg)
}

// purgeRequestTimeout bounds one purge call to the observability proxy; purgeWorkers is how many
// jobs one API replica runs at once.
const (
	purgeRequestTimeout = 30 * time.Second
	purgeWorkers        = 4
	// rescueStuckJobsAfter retries a job whose replica stopped mid-run, once its own timeout has also passed.
	rescueStuckJobsAfter = 2 * time.Minute
)

// purgeTransport traces each purge call on the API's tracer provider and sends its trace context.
func purgeTransport() http.RoundTripper {
	return otelhttp.NewTransport(http.DefaultTransport)
}

// newJobs returns the River client that runs workers' jobs, the periodic jobs and the telemetry purges, and
// the purge queue that inserts into it, which is nil without an observability proxy.
func newJobs(
	cfg PurgeConfig,
	softStopTimeout time.Duration,
	pool *pgxpool.Pool,
	sessionPool *pgxpool.Pool,
	signer ingesttoken.Signer,
	otel telemetry,
	workers *river.Workers,
	periodic []*river.PeriodicJob,
) (*river.Client[pgx.Tx], *purge.Queue, error) {
	if cfg.URL == "" {
		slog.Warn(
			"LOCO_OBS_PROXY_URL is not set; deleting resources, workspaces and organizations keeps their telemetry",
		)
	} else {
		httpClient := &http.Client{Timeout: purgeRequestTimeout, Transport: purgeTransport()}
		transport := connecthttp.NewTransport(httpClient, cfg.URL)
		proxy := telemetryv1connect.NewTelemetryServiceClient(connect.NewClient(transport))
		river.AddWorker(workers, purge.NewWorker(proxy, signer))
	}
	driver := &jobDriver{Driver: riverpgxv5.New(pool), sessions: riverpgxv5.New(sessionPool)}
	client, err := river.NewClient(driver, &river.Config{
		Logger:       slog.Default(),
		Middleware:   []rivertype.Middleware{otel.riverMiddleware()},
		PeriodicJobs: periodic,
		Queues: map[string]river.QueueConfig{
			river.QueueDefault:              {MaxWorkers: purgeWorkers},
			periodicQueue:                   {MaxWorkers: len(periodic)},
			webhooks.Queue:                  {MaxWorkers: webhooks.Workers},
			service.GitHubSourceQueue:       {MaxWorkers: service.GitHubSourceWorkers},
			service.PullRequestPreviewQueue: {MaxWorkers: service.PullRequestPreviewWorkers},
		},
		RescueStuckJobsAfter: rescueStuckJobsAfter,
		SoftStopTimeout:      softStopTimeout,
		Workers:              workers,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("create job queue: %w", err)
	}
	if cfg.URL == "" {
		return client, nil, nil
	}
	return client, purge.NewQueue(client, cfg.Delay), nil
}

// stopJobs stops fetching jobs and waits for the running ones, which the queue's soft stop
// timeout cancels when they outlast it.
func stopJobs(client *river.Client[pgx.Tx]) {
	if err := client.Stop(context.Background()); err != nil {
		slog.Error("failed to stop the job queue", "error", err)
	}
}

// jobDriver keeps River's SQL on the transaction pool and its LISTEN session direct.
type jobDriver struct {
	*riverpgxv5.Driver
	sessions *riverpgxv5.Driver
}

func (d *jobDriver) GetListener(params *riverdriver.GetListenenerParams) riverdriver.Listener {
	return d.sessions.GetListener(params)
}

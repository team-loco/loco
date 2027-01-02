package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"sigs.k8s.io/controller-runtime/pkg/client"
	kubeconfig "sigs.k8s.io/controller-runtime/pkg/client/config"

	"github.com/team-loco/loco/api/alerts"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/bucketstorage"
	"github.com/team-loco/loco/api/dnsrecords"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/service"
	"github.com/team-loco/loco/api/storagecount"
	"github.com/team-loco/loco/api/storemetrics"
	"github.com/team-loco/loco/api/sweepers"
	"github.com/team-loco/loco/api/tvm"
	"github.com/team-loco/loco/api/webhooks"
)

const (
	// periodicQueue keeps a long sweep from delaying the purges in the default queue.
	periodicQueue = "periodic"
	// periodicMaxAttempts bounds the retries of a failed run; the next interval runs the job again.
	periodicMaxAttempts = 3
	// retentionInterval is how often events, audit records and webhook deliveries past retention are deleted.
	retentionInterval = time.Hour
	// placementWindowInterval is how often expired placement windows are deleted.
	placementWindowInterval = 10 * time.Minute
	// storeMetricsInterval is how often one replica samples the health of PostgreSQL and ClickHouse.
	storeMetricsInterval = time.Minute
	// alertsInterval is how often one replica evaluates the installation alerts.
	alertsInterval = time.Minute
	// tokenCleanupInterval is how often expired tokens, cluster assertions and sign-in state are deleted.
	tokenCleanupInterval = time.Minute
	// dnsRecordsInterval is how often one replica publishes the workers' DNS records.
	dnsRecordsInterval = time.Minute
	// previewSweepInterval is how often expired preview environments are torn down.
	previewSweepInterval = 5 * time.Minute
	// volumeSweepInterval is how often volumes past their retention are deleted.
	volumeSweepInterval = 5 * time.Minute
)

// periodicInsertOpts queues no run of a job while another waits, runs or awaits a retry.
var periodicInsertOpts = river.InsertOpts{
	MaxAttempts: periodicMaxAttempts,
	Queue:       periodicQueue,
	UniqueOpts: river.UniqueOpts{ByState: []rivertype.JobState{
		rivertype.JobStateAvailable,
		rivertype.JobStatePending,
		rivertype.JobStateRetryable,
		rivertype.JobStateRunning,
		rivertype.JobStateScheduled,
	}},
}

// housekeeping is the API's scheduled work; sweepers of unconfigured stores, stores while metrics are off and
// bucketStorage without ClickHouse are nil.
type housekeeping struct {
	machine          *tvm.VendingMachine
	queries          genDb.Querier
	placementWindows *sweepers.PlacementWindowSweeper
	previews         *service.PreviewSweeper
	volumes          *service.VolumeSweeper
	clusterSilence   *sweepers.ClusterSilenceSweeper
	sources          *sweepers.SourceSweeper
	waitingBuilds    *service.WaitingBuildStarter
	images           *sweepers.ImageSweeper
	registry         *sweepers.RegistrySweeper
	stores           *storemetrics.Collector
	alerts           *alerts.Evaluator
	dns              *dnsrecords.Publisher
	bucketStorage    *bucketstorage.Enforcer
}

// schedule adds each job's worker to workers and returns the jobs' schedules. The preview and
// volume sweepers need the purge queue of the job queue these schedules go to, so their jobs read
// h.previews and h.volumes when they run.
func (h *housekeeping) schedule(workers *river.Workers, ac *APIConfig) []*river.PeriodicJob {
	tokenRetention := limits.ExpiredTokenRetentionDays.Value(ac.CountLimits)
	jobs := []*river.PeriodicJob{
		every[tokenCleanupArgs](workers, tokenCleanupInterval, func(ctx context.Context) error {
			return h.machine.Cleanup(ctx, tokenRetention)
		}),
		every[eventsRetentionArgs](workers, retentionInterval, func(ctx context.Context) error {
			return events.DeleteExpired(ctx, h.queries, ac.EventsRetention)
		}),
		every[auditRetentionArgs](workers, retentionInterval, func(ctx context.Context) error {
			return audit.DeleteExpired(ctx, h.queries, ac.AuditRetention)
		}),
		every[webhookRetentionArgs](workers, retentionInterval, func(ctx context.Context) error {
			return webhooks.DeleteExpired(ctx, h.queries, webhooks.DeliveryRetention)
		}),
		every[gitHubDeliveryRetentionArgs](workers, retentionInterval, func(ctx context.Context) error {
			cutoff := time.Now().Add(-service.GitHubDeliveryRetention)
			if _, err := h.queries.DeleteGitHubDeliveriesBefore(ctx, cutoff); err != nil {
				return fmt.Errorf("delete expired GitHub deliveries: %w", err)
			}
			return nil
		}),
		every[placementWindowSweepArgs](workers, placementWindowInterval, h.placementWindows.Run),
		every[waitingBuildsArgs](workers, service.WaitingBuildsInterval, h.waitingBuilds.Run),
		every[previewSweepArgs](workers, previewSweepInterval, func(ctx context.Context) error {
			return h.previews.Run(ctx)
		}),
		every[volumeSweepArgs](workers, volumeSweepInterval, func(ctx context.Context) error {
			return h.volumes.Run(ctx)
		}),
		every[clusterSilenceSweepArgs](workers, ac.HeartbeatInterval, h.clusterSilence.Run),
		every[alertsArgs](workers, alertsInterval, h.alerts.Run),
		every[storageCountArgs](workers, storagecount.Interval, storagecount.New(h.queries).Run),
	}
	if h.sources != nil {
		jobs = append(jobs, every[sourceSweepArgs](workers, ac.SourceSweep.Interval, h.sources.Run))
	}
	if h.images != nil {
		jobs = append(jobs, every[imageSweepArgs](workers, ac.ImageSweep.Interval, h.images.Run))
	}
	if h.registry != nil {
		jobs = append(jobs, every[registrySweepArgs](workers, ac.RegistryAuth.CredentialSweep, h.registry.Run))
	}
	if h.stores != nil {
		jobs = append(jobs, every[storeMetricsArgs](workers, storeMetricsInterval, h.stores.Run))
	}
	if h.dns != nil {
		jobs = append(jobs, every[dnsRecordsArgs](workers, dnsRecordsInterval, h.dns.Run))
	}
	if h.bucketStorage != nil {
		jobs = append(jobs, every[bucketStorageArgs](workers, bucketstorage.Interval, h.bucketStorage.Run))
	}
	return jobs
}

// every adds work's worker to workers and schedules it once per interval on one replica, starting when a
// replica becomes the leader.
func every[T river.JobArgs](
	workers *river.Workers,
	interval time.Duration,
	work func(context.Context) error,
) *river.PeriodicJob {
	river.AddWorker(workers, &periodicWorker[T]{interval: interval, work: work})
	return river.NewPeriodicJob(
		river.PeriodicInterval(interval),
		func() (river.JobArgs, *river.InsertOpts) {
			opts := periodicInsertOpts
			return *new(T), &opts
		},
		&river.PeriodicJobOpts{RunOnStart: true},
	)
}

type periodicWorker[T river.JobArgs] struct {
	river.WorkerDefaults[T]

	interval time.Duration
	work     func(context.Context) error
}

func (w *periodicWorker[T]) Work(ctx context.Context, job *river.Job[T]) error {
	err := w.work(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "periodic job failed", "kind", job.Kind, "attempt", job.Attempt, "error", err)
	}
	return err
}

// Timeout cancels a run that outlasts its interval.
func (w *periodicWorker[T]) Timeout(*river.Job[T]) time.Duration {
	return w.interval
}

type storageCountArgs struct{}

func (storageCountArgs) Kind() string { return "storage_count" }

type tokenCleanupArgs struct{}

func (tokenCleanupArgs) Kind() string { return "token_cleanup" }

type eventsRetentionArgs struct{}

func (eventsRetentionArgs) Kind() string { return "events_retention" }

type auditRetentionArgs struct{}

func (auditRetentionArgs) Kind() string { return "audit_retention" }

type webhookRetentionArgs struct{}

func (webhookRetentionArgs) Kind() string { return "webhook_delivery_retention" }

type gitHubDeliveryRetentionArgs struct{}

func (gitHubDeliveryRetentionArgs) Kind() string { return "github_delivery_retention" }

type previewSweepArgs struct{}

func (previewSweepArgs) Kind() string { return "preview_sweep" }

type volumeSweepArgs struct{}

func (volumeSweepArgs) Kind() string { return "volume_sweep" }

type placementWindowSweepArgs struct{}

func (placementWindowSweepArgs) Kind() string { return "placement_window_sweep" }

type clusterSilenceSweepArgs struct{}

func (clusterSilenceSweepArgs) Kind() string { return "cluster_silence_sweep" }

type sourceSweepArgs struct{}

func (sourceSweepArgs) Kind() string { return "source_sweep" }

type waitingBuildsArgs struct{}

func (waitingBuildsArgs) Kind() string { return "waiting_builds" }

type imageSweepArgs struct{}

func (imageSweepArgs) Kind() string { return "image_sweep" }

type registrySweepArgs struct{}

func (registrySweepArgs) Kind() string { return "registry_credential_sweep" }

type storeMetricsArgs struct{}

func (storeMetricsArgs) Kind() string { return "store_metrics" }

type dnsRecordsArgs struct{}

func (dnsRecordsArgs) Kind() string { return "dns_records" }

type bucketStorageArgs struct{}

func (bucketStorageArgs) Kind() string { return "bucket_storage" }

type alertsArgs struct{}

func (alertsArgs) Kind() string { return "installation_alerts" }

// newDNSPublisher returns the publisher of the DNS records of the clusters placements could reach.
func newDNSPublisher(ac *APIConfig, queries genDb.Querier, silentAfter time.Duration) (*dnsrecords.Publisher, error) {
	restConfig, err := kubeconfig.GetConfig()
	if err != nil {
		return nil, fmt.Errorf("load the Kubernetes config for DNS records: %w", err)
	}
	kube, err := client.New(restConfig, client.Options{})
	if err != nil {
		return nil, fmt.Errorf("create the DNS records client: %w", err)
	}
	return dnsrecords.NewPublisher(queries, kube, ac.DNS, silentAfter, ac.TargetPlatform), nil
}

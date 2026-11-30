package main

import (
	"context"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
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

// housekeeping is the work the API runs on a schedule; the sweepers of unconfigured stores are nil.
type housekeeping struct {
	machine          *tvm.VendingMachine
	queries          genDb.Querier
	placementWindows *sweepers.PlacementWindowSweeper
	clusterSilence   *sweepers.ClusterSilenceSweeper
	sources          *sweepers.SourceSweeper
	images           *sweepers.ImageSweeper
	registry         *sweepers.RegistrySweeper
}

func (h housekeeping) jobs(ac *APIConfig) []periodicJob {
	tokenRetention := limits.ExpiredTokenRetentionDays.Value(ac.CountLimits)
	jobs := []periodicJob{
		every[tokenCleanupArgs](ac.TokenCleanupInterval, func(ctx context.Context) error {
			return h.machine.Cleanup(ctx, tokenRetention)
		}),
		every[eventsRetentionArgs](retentionInterval, func(ctx context.Context) error {
			return events.DeleteExpired(ctx, h.queries, ac.EventsRetention)
		}),
		every[auditRetentionArgs](retentionInterval, func(ctx context.Context) error {
			return audit.DeleteExpired(ctx, h.queries, ac.AuditRetention)
		}),
		every[webhookRetentionArgs](retentionInterval, func(ctx context.Context) error {
			return webhooks.DeleteExpired(ctx, h.queries, webhooks.DeliveryRetention)
		}),
		every[placementWindowSweepArgs](placementWindowInterval, h.placementWindows.Run),
		every[clusterSilenceSweepArgs](ac.HeartbeatInterval, h.clusterSilence.Run),
	}
	if h.sources != nil {
		jobs = append(jobs, every[sourceSweepArgs](ac.SourceSweep.Interval, h.sources.Run))
	}
	if h.images != nil {
		jobs = append(jobs, every[imageSweepArgs](ac.ImageSweep.Interval, h.images.Run))
	}
	if h.registry != nil {
		jobs = append(jobs, every[registrySweepArgs](ac.RegistryAuth.CredentialSweep, h.registry.Run))
	}
	return jobs
}

// periodicJob is a River periodic job and the worker that runs it.
type periodicJob struct {
	register func(*river.Workers)
	schedule *river.PeriodicJob
}

// every runs work once per interval on one replica, starting when a replica becomes the leader.
func every[T river.JobArgs](interval time.Duration, work func(context.Context) error) periodicJob {
	return periodicJob{
		register: func(workers *river.Workers) {
			river.AddWorker(workers, &periodicWorker[T]{interval: interval, work: work})
		},
		schedule: river.NewPeriodicJob(
			river.PeriodicInterval(interval),
			func() (river.JobArgs, *river.InsertOpts) {
				opts := periodicInsertOpts
				return *new(T), &opts
			},
			&river.PeriodicJobOpts{RunOnStart: true},
		),
	}
}

type periodicWorker[T river.JobArgs] struct {
	river.WorkerDefaults[T]

	interval time.Duration
	work     func(context.Context) error
}

func (w *periodicWorker[T]) Work(ctx context.Context, _ *river.Job[T]) error {
	return w.work(ctx)
}

// Timeout cancels a run that outlasts its interval.
func (w *periodicWorker[T]) Timeout(*river.Job[T]) time.Duration {
	return w.interval
}

type tokenCleanupArgs struct{}

func (tokenCleanupArgs) Kind() string { return "token_cleanup" }

type eventsRetentionArgs struct{}

func (eventsRetentionArgs) Kind() string { return "events_retention" }

type auditRetentionArgs struct{}

func (auditRetentionArgs) Kind() string { return "audit_retention" }

type webhookRetentionArgs struct{}

func (webhookRetentionArgs) Kind() string { return "webhook_delivery_retention" }

type placementWindowSweepArgs struct{}

func (placementWindowSweepArgs) Kind() string { return "placement_window_sweep" }

type clusterSilenceSweepArgs struct{}

func (clusterSilenceSweepArgs) Kind() string { return "cluster_silence_sweep" }

type sourceSweepArgs struct{}

func (sourceSweepArgs) Kind() string { return "source_sweep" }

type imageSweepArgs struct{}

func (imageSweepArgs) Kind() string { return "image_sweep" }

type registrySweepArgs struct{}

func (registrySweepArgs) Kind() string { return "registry_credential_sweep" }

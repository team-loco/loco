package main

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/db"
	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/sourcebucket"
	"github.com/team-loco/loco/api/service"
	"github.com/team-loco/loco/api/sweepers"
	"github.com/team-loco/loco/api/tvm"
	"go.opentelemetry.io/otel/metric/noop"
)

const (
	periodicRunTimeout = 30 * time.Second
	// rescueTimeout covers River's 30-second rescue interval, the retry backoff and the scheduler.
	rescueTimeout = 90 * time.Second
)

type emptyBucket struct{}

func (emptyBucket) Delete(context.Context, string) error { return nil }

func (emptyBucket) List(context.Context, string, string, int32) ([]sourcebucket.Object, bool, error) {
	return nil, false, nil
}

type emptyRegistry struct{}

func (emptyRegistry) DeleteManifest(context.Context, string, string) error { return nil }

func (emptyRegistry) Repositories(context.Context, string, int) ([]string, error) { return nil, nil }

func (emptyRegistry) Tags(context.Context, string) ([]string, error) { return nil, nil }

func (emptyRegistry) TagDigest(context.Context, string, string) (string, error) { return "", nil }

func startJobs(t *testing.T, pool *pgxpool.Pool, workers *river.Workers, periodic []*river.PeriodicJob) {
	t.Helper()
	queryPool := pool
	if address := os.Getenv("LOCO_TEST_POOL_ADDRESS"); address != "" {
		var err error
		queryPool, err = db.NewPool(t.Context(), db.Config{
			URL: pool.Config().ConnConfig.ConnString(), PoolAddress: address,
			MaxConns: 25, MinConns: 20, StatementTimeout: 15 * time.Second,
		}, noop.NewMeterProvider())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(queryPool.Close)
	}
	client, _, err := newJobs(PurgeConfig{}, time.Second, queryPool, pool, nil, telemetry{}, workers, periodic)
	if err != nil {
		t.Fatal(err)
	}
	if err = client.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopJobs(client) })
}

// insertRunning inserts a token cleanup job as a replica that started it at startedAt left it.
func insertRunning(t *testing.T, pool *pgxpool.Pool, startedAt time.Time) {
	t.Helper()
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{})
	if err != nil {
		t.Fatal(err)
	}
	opts := periodicInsertOpts
	inserted, err := client.Insert(t.Context(), tokenCleanupArgs{}, &opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(t.Context(),
		"UPDATE river_job SET state = 'running', attempt = 1, attempted_at = $2 WHERE id = $1",
		inserted.Job.ID, startedAt,
	); err != nil {
		t.Fatal(err)
	}
}

func TestPeriodicJobIsNotQueuedWhileItRuns(t *testing.T) {
	pool := dbtest.NewPool(t)
	insertRunning(t, pool, time.Now())
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{})
	if err != nil {
		t.Fatal(err)
	}
	opts := periodicInsertOpts
	second, err := client.Insert(t.Context(), tokenCleanupArgs{}, &opts)
	if err != nil {
		t.Fatal(err)
	}
	if !second.UniqueSkippedAsDuplicate {
		t.Fatalf("second run queued as job %d while the first runs", second.Job.ID)
	}
}

func TestStuckPeriodicJobIsRescued(t *testing.T) {
	pool := dbtest.NewPool(t)
	insertRunning(t, pool, time.Now().Add(-10*time.Minute))
	ran := make(chan struct{}, 1)
	workers := river.NewWorkers()
	cleanup := every[tokenCleanupArgs](workers, time.Minute, func(context.Context) error {
		select {
		case ran <- struct{}{}:
		default:
		}
		return nil
	})
	startJobs(t, pool, workers, []*river.PeriodicJob{cleanup})
	select {
	case <-ran:
	case <-time.After(rescueTimeout):
		t.Fatal("the stuck token cleanup never ran again")
	}
}

func TestJobsRunEveryPeriodicJob(t *testing.T) {
	pool := dbtest.NewPool(t)
	queries := genDb.New(pool)
	ac := &APIConfig{
		EventsRetention:   time.Hour,
		AuditRetention:    time.Hour,
		HeartbeatInterval: time.Minute,
		SourceSweep: sweepers.SourceSweepConfig{
			Interval: time.Minute, BuildBatch: 1, OrphanPageSize: 1, OrphanMaxPages: 1,
		},
		ImageSweep: sweepers.ImageSweepConfig{
			Interval: time.Minute, Retention: 1, BuildBatch: 1, RepositoryBatch: 1, TagBatch: 1,
		},
		RegistryAuth: RegistryAuthConfig{CredentialSweep: time.Minute},
	}
	periodic := housekeeping{
		machine:          tvm.NewVendingMachine(queries, tvm.Config{}),
		queries:          queries,
		placementWindows: sweepers.NewPlacementWindowSweeper(pool),
		clusterSilence:   sweepers.NewClusterSilenceSweeper(pool, time.Minute),
		sources: sweepers.NewSourceSweeper(
			pool, queries, emptyBucket{}, ac.SourceSweep, service.FinishBuildDeployments,
		),
		waitingBuilds: service.NewWaitingBuildStarter(
			pool, service.BuildConfig{ClusterSilentAfter: time.Minute}, limits.Defaults(),
		),
		images:   sweepers.NewImageSweeper(pool, queries, emptyRegistry{}, ac.ImageSweep),
		registry: sweepers.NewRegistrySweeper(pool),
	}
	expired, kept := uuid.New(), uuid.New()
	if _, err := pool.Exec(t.Context(), `INSERT INTO github_deliveries (id, created_at)
		VALUES ($1, NOW() - INTERVAL '8 days'), ($2, NOW() - INTERVAL '6 days')`, expired, kept); err != nil {
		t.Fatal(err)
	}
	workers := river.NewWorkers()
	startJobs(t, pool, workers, periodic.schedule(workers, ac))

	want := []string{
		"audit_retention", "cluster_silence_sweep", "events_retention", "github_delivery_retention", "image_sweep",
		"placement_window_sweep", "registry_credential_sweep", "source_sweep", "storage_count", "token_cleanup",
		"waiting_builds", "webhook_delivery_retention",
	}
	deadline := time.Now().Add(periodicRunTimeout)
	for {
		var completed []string
		if err := pool.QueryRow(t.Context(),
			"SELECT coalesce(array_agg(DISTINCT kind ORDER BY kind), '{}') FROM river_job WHERE state = 'completed'",
		).Scan(&completed); err != nil {
			t.Fatal(err)
		}
		if slices.Equal(completed, want) {
			var remaining []uuid.UUID
			if err := pool.QueryRow(t.Context(), "SELECT coalesce(array_agg(id), '{}') FROM github_deliveries").
				Scan(&remaining); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(remaining, []uuid.UUID{kept}) {
				t.Fatalf("GitHub deliveries after retention = %v, want only %s", remaining, kept)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("completed jobs = %v, want %v", completed, want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// insertWaitingBuild queues a build without a cluster in an organization of its own.
func insertWaitingBuild(t *testing.T, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := pool.QueryRow(t.Context(), `
WITH org AS (
    INSERT INTO organizations (name) VALUES (gen_random_uuid()::text) RETURNING id
), workspace AS (
    INSERT INTO workspaces (org_id, name, created_by) SELECT id, 'ws', gen_random_uuid() FROM org RETURNING id
), resource AS (
    INSERT INTO resources (workspace_id, slug, name, type, description, created_by)
    SELECT id, 'svc', 'svc', 'service', '', gen_random_uuid() FROM workspace RETURNING id
)
INSERT INTO builds (resource_id, status, source_type, source_key, source_size, image_repository, platform,
                    requested_by_audit_id)
SELECT id, 'queued', 'upload', gen_random_uuid()::text, 1, 'registry.loco.test/x', 'linux/amd64', $1 FROM resource
RETURNING id`, dbtest.AuditRecord(t, pool, audit.BuildRequested)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestAFailingOrganizationDoesNotDelayTheNextRun(t *testing.T) {
	pool := dbtest.NewPool(t)
	dbtest.SeedRegion(t, pool, "us-ca-1")
	if _, err := pool.Exec(t.Context(), `
WITH c AS (
    INSERT INTO clusters (platforms, name, region, provider, is_active, is_default)
    VALUES (ARRAY['linux/amd64'], 'c1', 'us-ca-1', 'kind', true, true) RETURNING id
)
INSERT INTO cluster_heartbeats (cluster_id, last_heartbeat, health_status) SELECT id, NOW(), 'healthy' FROM c`,
	); err != nil {
		t.Fatal(err)
	}
	failing := insertWaitingBuild(t, pool)
	if _, err := pool.Exec(t.Context(), `
CREATE FUNCTION refuse_start() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE 'refused'; END $$;
CREATE TRIGGER refuse_start BEFORE UPDATE ON builds FOR EACH ROW WHEN (OLD.id = '`+failing.String()+`')
EXECUTE FUNCTION refuse_start()`); err != nil {
		t.Fatal(err)
	}
	starter := service.NewWaitingBuildStarter(
		pool, service.BuildConfig{ClusterSilentAfter: time.Minute}, limits.Defaults(),
	)
	runs := make(chan struct{}, 1)
	workers := river.NewWorkers()
	job := every[waitingBuildsArgs](workers, service.WaitingBuildsInterval, func(ctx context.Context) error {
		err := starter.Run(ctx)
		select {
		case runs <- struct{}{}:
		default:
		}
		return err
	})
	startJobs(t, pool, workers, []*river.PeriodicJob{job})
	// A job that failed twice waits 16 seconds for its third attempt.
	<-runs
	<-runs
	next := insertWaitingBuild(t, pool)
	deadline := time.Now().Add(2 * service.WaitingBuildsInterval)
	for {
		var started bool
		if err := pool.QueryRow(t.Context(), `SELECT cluster_id IS NOT NULL FROM builds WHERE id = $1`, next).
			Scan(&started); err != nil {
			t.Fatal(err)
		}
		if started {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the waiting build did not start on schedule after runs with a failing organization")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

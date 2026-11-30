package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/sourcebucket"
	"github.com/team-loco/loco/api/service"
	"github.com/team-loco/loco/api/sweepers"
	"github.com/team-loco/loco/api/tvm"
)

const periodicRunTimeout = 30 * time.Second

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

func TestJobsRunEveryPeriodicJob(t *testing.T) {
	pool := dbtest.NewPool(t)
	queries := genDb.New(pool)
	ac := &APIConfig{
		TokenCleanupInterval: time.Minute,
		EventsRetention:      time.Hour,
		AuditRetention:       time.Hour,
		HeartbeatInterval:    time.Minute,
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
		images:   sweepers.NewImageSweeper(pool, queries, emptyRegistry{}, ac.ImageSweep),
		registry: sweepers.NewRegistrySweeper(pool),
	}
	client, _, err := newJobs(PurgeConfig{}, time.Second, pool, nil, telemetry{}, periodic.jobs(ac))
	if err != nil {
		t.Fatal(err)
	}
	if err = client.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopJobs(client) })

	want := []string{
		"audit_retention", "cluster_silence_sweep", "events_retention", "image_sweep",
		"placement_window_sweep", "registry_credential_sweep", "source_sweep", "token_cleanup",
		"webhook_delivery_retention",
	}
	deadline := time.Now().Add(periodicRunTimeout)
	for {
		var completed []string
		if err = pool.QueryRow(t.Context(),
			"SELECT coalesce(array_agg(DISTINCT kind ORDER BY kind), '{}') FROM river_job WHERE state = 'completed'",
		).Scan(&completed); err != nil {
			t.Fatal(err)
		}
		if slices.Equal(completed, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("completed jobs = %v, want %v", completed, want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

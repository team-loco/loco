package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/sweepers"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
)

func TestAHeartbeatDoesNotWaitForAWriteThatSharesTheCluster(t *testing.T) {
	t.Parallel()
	locks := map[string]func(context.Context, *genDb.Queries, uuid.UUID) error{
		"assignable cluster": func(ctx context.Context, q *genDb.Queries, id uuid.UUID) error {
			_, err := q.LockAssignableCluster(ctx, id)
			return err
		},
		"sync generation": func(ctx context.Context, q *genDb.Queries, id uuid.UUID) error {
			_, err := q.LockClusterSyncGeneration(ctx, id)
			return err
		},
	}
	for name, lock := range locks {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newDeployFixture(t)
			server := f.agentServer()
			server.recordCurrentHeartbeat(t.Context(), f.clusterID, healthyHeartbeat())
			first := f.heartbeatAt(t)
			holdTx(t, f, func(ctx context.Context, tx pgx.Tx) error { return lock(ctx, genDb.New(tx), f.clusterID) })

			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			server.recordCurrentHeartbeat(
				ctx, f.clusterID, &agentv1.Heartbeat{Role: clusterv1.ClusterRole_CLUSTER_ROLE_ALL},
			)
			if at, health := f.storedHeartbeat(t); !at.After(*first) || health != clusterHealthDegraded {
				t.Fatalf("heartbeat at %v (first %v), health %q, want a later degraded heartbeat", at, first, health)
			}
		})
	}
}

func TestHeartbeatsFlowWhileARoleChangeWaitsForADeployThatCheckedIt(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.agentServer().recordCurrentHeartbeat(t.Context(), f.clusterID, healthyHeartbeat())
	stream := openReportStream(t, startSyncServer(t, f), f.clusterID)
	release := holdTx(t, f, func(ctx context.Context, tx pgx.Tx) error {
		_, err := genDb.New(tx).LockAssignableCluster(ctx, f.clusterID)
		return err
	})

	builds := healthyHeartbeat()
	builds.Role = clusterv1.ClusterRole_CLUSTER_ROLE_BUILDS
	report(stream, heartbeatMessage(builds))
	dbtest.WaitForLockWaiters(t, f.pool, 1)
	first, _ := f.storedHeartbeat(t)

	apps := proto.CloneOf(builds)
	apps.Role = clusterv1.ClusterRole_CLUSTER_ROLE_APPS
	apps.Health.ControllerHealthy = false
	report(stream, heartbeatMessage(apps))
	waitFor(t, "a second heartbeat recorded while the role change waits", func() bool {
		at, health := f.storedHeartbeat(t)
		return at.After(first) && health == clusterHealthDegraded
	})
	if role := f.role(t); role != genDb.ClusterRoleAll {
		t.Fatalf("role = %s while a deploy that checked it is open, want all", role)
	}

	release()
	waitFor(t, "the newest role stored after the deploy", func() bool { return f.role(t) == genDb.ClusterRoleApps })
}

func TestAnUnchangedCapabilityReportDoesNotWaitForADeploy(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	reportCapabilities(t, f.agentServer(), f.clusterID, healthyHeartbeat())
	generation, err := f.queries.GetClusterSyncGeneration(t.Context(), f.clusterID)
	if err != nil {
		t.Fatal(err)
	}
	holdTx(t, f, func(ctx context.Context, tx pgx.Tx) error {
		_, err := genDb.New(tx).LockAssignableCluster(ctx, f.clusterID)
		return err
	})

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := f.queries.UpdateClusterReport(ctx, genDb.UpdateClusterReportParams{
		HasCapacity: true,
		ID:          f.clusterID, Generation: generation, Role: genDb.ClusterRoleAll,
		Domains: []string{}, GatewayAddresses: []string{}, Platforms: []string{testPlatform},
	}); err != nil {
		t.Fatalf("an unchanged report while a deploy held the cluster: %v", err)
	}
}

func TestAHeartbeatStoresItsGatewayAddressesSortedAndDistinct(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	heartbeat := healthyHeartbeat()
	heartbeat.GatewayAddresses = []string{testGatewayHost, "203.0.113.7", testGatewayHost}
	reportCapabilities(t, f.agentServer(), f.clusterID, heartbeat)
	if got, want := f.gatewayAddresses(t), []string{"203.0.113.7", testGatewayHost}; !slices.Equal(got, want) {
		t.Fatalf("stored addresses = %v, want %v", got, want)
	}
	heartbeat.GatewayAddresses = []string{"203.0.113.8"}
	reportCapabilities(t, f.agentServer(), f.clusterID, heartbeat)
	if got := f.gatewayAddresses(t); !slices.Equal(got, []string{"203.0.113.8"}) {
		t.Fatalf("stored addresses = %v, want [203.0.113.8]", got)
	}
}

func TestAHeartbeatWithManyGatewayAddressesIsAccepted(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	session := newSyncSession(f.agentServer(), f.clusterID, func(*agentv1.SyncResponse) error { return nil })
	heartbeat := healthyHeartbeat()
	for i := range 20 {
		heartbeat.GatewayAddresses = append(heartbeat.GatewayAddresses, fmt.Sprintf("203.0.113.%d", i+10))
	}
	if err := session.handle(t.Context(), heartbeatMessage(heartbeat)); err != nil {
		t.Fatal(err)
	}
	if err := applyQueuedReports(t.Context(), session); err != nil {
		t.Fatal(err)
	}
	if got := f.gatewayAddresses(t); len(got) != len(heartbeat.GetGatewayAddresses()) {
		t.Fatalf(
			"stored %d addresses, want all %d the heartbeat reported",
			len(got),
			len(heartbeat.GetGatewayAddresses()),
		)
	}
}

func TestAnUnreadGatewayKeepsTheStoredDomainsAndAddresses(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	heartbeat := healthyHeartbeat()
	heartbeat.Domains = []string{"apps.test"}
	heartbeat.GatewayAddresses = []string{testGatewayHost}
	reportCapabilities(t, f.agentServer(), f.clusterID, heartbeat)
	unread := healthyHeartbeat()
	unread.GatewayUnread = true
	reportCapabilities(t, f.agentServer(), f.clusterID, unread)
	if got := f.gatewayAddresses(t); !slices.Equal(got, []string{testGatewayHost}) {
		t.Fatalf("stored addresses = %v, want [%s] kept", got, testGatewayHost)
	}
	var domains []string
	if err := f.pool.QueryRow(t.Context(), `SELECT domains FROM clusters WHERE id = $1`, f.clusterID).
		Scan(&domains); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(domains, []string{"apps.test"}) {
		t.Fatalf("stored domains = %v, want [apps.test] kept", domains)
	}
}

const testGatewayHost = "lb.example.net"

func (f *deployFixture) gatewayAddresses(t *testing.T) []string {
	t.Helper()
	var addresses []string
	if err := f.pool.QueryRow(t.Context(),
		`SELECT gateway_addresses FROM clusters WHERE id = $1`, f.clusterID,
	).Scan(&addresses); err != nil {
		t.Fatal(err)
	}
	return addresses
}

func TestAnInvalidHeartbeatChangesNothing(t *testing.T) {
	t.Parallel()
	f := newSilentDeployFixture(t)
	session := newSyncSession(f.agentServer(), f.clusterID, func(*agentv1.SyncResponse) error { return nil })
	if err := session.handle(t.Context(), heartbeatMessage(&agentv1.Heartbeat{})); err != nil {
		t.Fatal(err)
	}
	if at := f.heartbeatAt(t); at != nil || len(session.capabilities) != 0 {
		t.Fatalf("an invalid heartbeat stored liveness at %v and queued %d capabilities, want neither",
			at, len(session.capabilities))
	}
}

func TestAStaleGenerationDoesNotStoreCapabilities(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	stale, err := f.queries.GetClusterSyncGeneration(t.Context(), f.clusterID)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tx.Rollback(context.Background()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("roll back: %v", err)
		}
	})
	supersede := `UPDATE clusters SET sync_generation = sync_generation + 1 WHERE id = $1`
	if _, err := tx.Exec(t.Context(), supersede, f.clusterID); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	updated := make(chan error, 1)
	var update sync.WaitGroup
	t.Cleanup(update.Wait)
	update.Go(func() {
		updated <- f.queries.UpdateClusterReport(ctx, genDb.UpdateClusterReportParams{
			HasCapacity: true,
			ID:          f.clusterID, Generation: stale, Role: genDb.ClusterRoleBuilds,
			Domains: []string{}, GatewayAddresses: []string{}, Platforms: []string{testPlatform},
		})
	})
	dbtest.WaitForLockWaiters(t, f.pool, 1)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-updated; err != nil {
		t.Fatalf("update capabilities: %v", err)
	}
	if role := f.role(t); role != genDb.ClusterRoleAll {
		t.Fatalf("role = %s after an update from a stale generation, want all", role)
	}
}

func TestHeartbeatsDoNotWaitForAFullReportQueue(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	session := newSyncSession(f.agentServer(), f.clusterID, func(*agentv1.SyncResponse) error { return nil })
	for range cap(session.reports) {
		session.reports <- func(context.Context) {}
	}

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	healthy := healthyHeartbeat()
	if err := session.handle(ctx, heartbeatMessage(healthy)); err != nil {
		t.Fatalf("first heartbeat: %v", err)
	}
	first, _ := f.storedHeartbeat(t)
	degraded := proto.CloneOf(healthy)
	degraded.Health.ControllerHealthy = false
	if err := session.handle(ctx, heartbeatMessage(degraded)); err != nil {
		t.Fatalf("second heartbeat: %v", err)
	}
	if at, health := f.storedHeartbeat(t); !at.After(first) || health != clusterHealthDegraded {
		t.Fatalf("heartbeat at %v (first %v), health %q, want a later degraded heartbeat", at, first, health)
	}
}

func TestHeartbeatsKeepOnlyTheNewestCapabilities(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	session := newSyncSession(f.agentServer(), f.clusterID, func(*agentv1.SyncResponse) error { return nil })
	for _, role := range []clusterv1.ClusterRole{
		clusterv1.ClusterRole_CLUSTER_ROLE_APPS, clusterv1.ClusterRole_CLUSTER_ROLE_BUILDS,
	} {
		heartbeat := healthyHeartbeat()
		heartbeat.Role = role
		if err := session.handle(t.Context(), heartbeatMessage(heartbeat)); err != nil {
			t.Fatal(err)
		}
	}
	if pending := len(session.reports) + len(session.capabilities); pending != 1 {
		t.Fatalf("%d updates pending for two heartbeats, want 1", pending)
	}
	if err := applyQueuedReports(t.Context(), session); err != nil {
		t.Fatal(err)
	}
	if role := f.role(t); role != genDb.ClusterRoleBuilds {
		t.Fatalf("role = %s, want the newest heartbeat's builds", role)
	}
}

func heartbeatMessage(heartbeat *agentv1.Heartbeat) *agentv1.SyncRequest {
	return &agentv1.SyncRequest{Message: &agentv1.SyncRequest_Heartbeat{Heartbeat: heartbeat}}
}

// reportCapabilities stores the heartbeat's capabilities as the cluster's current stream does.
func reportCapabilities(t *testing.T, server *AgentServer, clusterID uuid.UUID, heartbeat *agentv1.Heartbeat) {
	t.Helper()
	generation, err := server.queries.GetClusterSyncGeneration(t.Context(), clusterID)
	if err != nil {
		t.Fatal(err)
	}
	server.recordClusterReport(t.Context(), clusterID, generation, heartbeat)
}

func healthyHeartbeat() *agentv1.Heartbeat {
	return &agentv1.Heartbeat{
		Role:     clusterv1.ClusterRole_CLUSTER_ROLE_ALL,
		Health:   &agentv1.AgentHealth{KubernetesHealthy: true, ControllerHealthy: true},
		Capacity: &agentv1.AgentCapacity{Platforms: []string{testPlatform}, Nodes: []*agentv1.NodeRoom{roomyNode}},
	}
}

// roomyNode is a node with room for every deployment a test makes that does not test the room itself.
var roomyNode = &agentv1.NodeRoom{
	Name: "roomy", Platform: testPlatform, CpuMillicoresFree: 64000, MemoryBytesFree: 256 << 30, PodsFree: 1000,
}

func (f *deployFixture) storedHeartbeat(t *testing.T) (time.Time, string) {
	t.Helper()
	var at time.Time
	var health string
	if err := f.pool.QueryRow(t.Context(),
		`SELECT last_heartbeat, health_status FROM cluster_heartbeats WHERE cluster_id = $1`, f.clusterID,
	).Scan(&at, &health); err != nil {
		t.Fatal(err)
	}
	return at, health
}

func (f *deployFixture) role(t *testing.T) genDb.ClusterRole {
	t.Helper()
	role, err := f.queries.GetClusterRole(t.Context(), f.clusterID)
	if err != nil {
		t.Fatal(err)
	}
	return role
}

// setHeartbeats records a heartbeat at the time and health for the clusters, or for every cluster
// when none is given. A cluster's first heartbeat reports the free room of roomyNode.
func setHeartbeats(t *testing.T, pool *pgxpool.Pool, at time.Time, health string, ids ...uuid.UUID) {
	t.Helper()
	upsert := `
INSERT INTO cluster_heartbeats (cluster_id, last_heartbeat, health_status, capacity_reported_at, capacity_nodes)
SELECT id, $2, $3, $2, $4 FROM clusters WHERE cardinality($1::uuid[]) = 0 OR id = ANY($1::uuid[])
ON CONFLICT (cluster_id) DO UPDATE
SET last_heartbeat = EXCLUDED.last_heartbeat, health_status = EXCLUDED.health_status`
	nodes := fmt.Sprintf(
		`[{"name":"roomy","platform":%q,"cpuMillicores":%d,"memoryBytes":%d,"pods":%d}]`,
		roomyNode.GetPlatform(),
		roomyNode.GetCpuMillicoresFree(),
		roomyNode.GetMemoryBytesFree(),
		roomyNode.GetPodsFree(),
	)
	if _, err := pool.Exec(context.Background(), upsert, append([]uuid.UUID{}, ids...), at, health, nodes); err != nil {
		t.Fatalf("set heartbeats: %v", err)
	}
}

func (f *deployFixture) clusterEvents(t *testing.T, eventType string) []map[string]any {
	t.Helper()
	return dbtest.InstallEvents(t, f.pool, eventType, f.clusterID)
}

func degradedHeartbeat() *agentv1.Heartbeat {
	return &agentv1.Heartbeat{
		Role:   clusterv1.ClusterRole_CLUSTER_ROLE_ALL,
		Health: &agentv1.AgentHealth{KubernetesHealthy: true},
	}
}

func TestHeartbeatRecordsOneEventPerHealthChange(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	server := f.agentServer()

	server.recordCurrentHeartbeat(t.Context(), f.clusterID, healthyHeartbeat())
	server.recordCurrentHeartbeat(t.Context(), f.clusterID, healthyHeartbeat())
	if changes := f.clusterEvents(t, "cluster.health_changed"); len(changes) != 0 {
		t.Fatalf("events for the first and a repeated healthy heartbeat = %v, want none", changes)
	}

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { server.recordCurrentHeartbeat(t.Context(), f.clusterID, degradedHeartbeat()) })
	}
	wg.Wait()
	changes := f.clusterEvents(t, "cluster.health_changed")
	if len(changes) != 1 {
		t.Fatalf("events after concurrent degraded heartbeats = %v, want one", changes)
	}
	if changes[0]["old"] != clusterHealthHealthy || changes[0]["new"] != clusterHealthDegraded {
		t.Fatalf("health change = %v, want healthy to degraded", changes[0])
	}
	if changes[0]["name"] == "" || changes[0]["region"] == "" {
		t.Fatalf("health change = %v, want the cluster name and region", changes[0])
	}

	server.recordCurrentHeartbeat(t.Context(), f.clusterID, healthyHeartbeat())
	changes = f.clusterEvents(t, "cluster.health_changed")
	if len(changes) != 2 || changes[1]["new"] != clusterHealthHealthy {
		t.Fatalf("events after recovery = %v, want a second one ending healthy", changes)
	}
}

func TestConcurrentFirstHeartbeatsRecordTheHealthChange(t *testing.T) {
	t.Parallel()
	f := newSilentDeployFixture(t)
	server := f.agentServer()
	var wg sync.WaitGroup
	wg.Go(func() { server.recordCurrentHeartbeat(t.Context(), f.clusterID, healthyHeartbeat()) })
	wg.Go(func() { server.recordCurrentHeartbeat(t.Context(), f.clusterID, degradedHeartbeat()) })
	wg.Wait()

	_, stored := f.storedHeartbeat(t)
	changes := f.clusterEvents(t, "cluster.health_changed")
	if len(changes) != 1 {
		t.Fatalf("events for two first heartbeats with different health = %v, want one", changes)
	}
	if changes[0]["new"] != stored {
		t.Fatalf("health change = %v, want it to end in the stored status %s", changes[0], stored)
	}
}

func (f *deployFixture) setLastHeartbeat(t *testing.T, ago time.Duration) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(),
		`UPDATE cluster_heartbeats SET last_heartbeat = now() - make_interval(secs => $2) WHERE cluster_id = $1`,
		f.clusterID, ago.Seconds()); err != nil {
		t.Fatal(err)
	}
}

func (f *deployFixture) concurrentHeartbeats(server *AgentServer, count int) {
	var wg sync.WaitGroup
	for range count {
		wg.Go(func() { server.recordCurrentHeartbeat(context.Background(), f.clusterID, healthyHeartbeat()) })
	}
	wg.Wait()
}

func TestHeartbeatsEndASilenceOnceAndTheNextOutageIsReported(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	server := f.agentServer()
	sweeper := sweepers.NewClusterSilenceSweeper(f.pool, ClusterSilentAfter(testHeartbeatInterval))
	silence := func() {
		t.Helper()
		f.setLastHeartbeat(t, 10*time.Minute)
		if silenced, err := sweeper.Sweep(t.Context()); err != nil || silenced != 1 {
			t.Fatalf("sweep silenced %d clusters, error %v, want 1", silenced, err)
		}
	}

	server.recordCurrentHeartbeat(t.Context(), f.clusterID, healthyHeartbeat())
	silence()
	f.concurrentHeartbeats(server, 4)
	silence()
	server.recordCurrentHeartbeat(t.Context(), f.clusterID, healthyHeartbeat())

	want := []string{"cluster.silent", "cluster.recovered", "cluster.silent", "cluster.recovered"}
	if got := dbtest.InstallEventTypes(t, f.pool, f.clusterID); !slices.Equal(got, want) {
		t.Fatalf("cluster events = %v, want %v", got, want)
	}
	recovered := f.clusterEvents(t, "cluster.recovered")
	if seconds, ok := recovered[0]["silentSeconds"].(float64); !ok || seconds < 590 {
		t.Fatalf("cluster.recovered data = %v, want about 600 silent seconds", recovered[0])
	}
}

func TestFirstHeartbeatEndsTheSilenceOfAClusterThatNeverReported(t *testing.T) {
	t.Parallel()
	f := newSilentDeployFixture(t)
	if _, err := f.pool.Exec(t.Context(),
		`UPDATE clusters SET join_token_used_at = now() - interval '10 minutes' WHERE id = $1`, f.clusterID,
	); err != nil {
		t.Fatal(err)
	}
	sweeper := sweepers.NewClusterSilenceSweeper(f.pool, ClusterSilentAfter(testHeartbeatInterval))
	if silenced, err := sweeper.Sweep(t.Context()); err != nil || silenced != 1 {
		t.Fatalf("sweep silenced %d clusters, error %v, want 1", silenced, err)
	}
	eligible := func() int {
		t.Helper()
		clusters, err := f.queries.ListEligibleClusters(t.Context(), genDb.ListEligibleClustersParams{
			SilentAfterSeconds: ClusterSilentAfter(testHeartbeatInterval).Seconds(), Platform: testPlatform,
		})
		if err != nil {
			t.Fatal(err)
		}
		return len(clusters)
	}
	if got := eligible(); got != 0 {
		t.Fatalf("%d clusters take deploys before any heartbeat, want 0", got)
	}

	f.concurrentHeartbeats(f.agentServer(), 4)
	want := []string{events.ClusterSilent, events.ClusterRecovered}
	if got := dbtest.InstallEventTypes(t, f.pool, f.clusterID); !slices.Equal(got, want) {
		t.Fatalf("cluster events = %v, want %v", got, want)
	}
	recovered := f.clusterEvents(t, events.ClusterRecovered)
	if seconds, ok := recovered[0]["silentSeconds"].(float64); !ok || seconds < 590 {
		t.Fatalf("cluster.recovered data = %v, want about 600 silent seconds", recovered[0])
	}
	if got := eligible(); got != 1 {
		t.Fatalf("%d clusters take deploys after a healthy heartbeat, want 1", got)
	}
}

func TestHeartbeatReportsAnOutageTheSweeperMissed(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	server := f.agentServer()
	server.recordCurrentHeartbeat(t.Context(), f.clusterID, healthyHeartbeat())
	f.setLastHeartbeat(t, 2*ClusterSilentAfter(testHeartbeatInterval))

	f.concurrentHeartbeats(server, 4)
	if silent := f.clusterEvents(t, "cluster.silent"); len(silent) != 1 {
		t.Fatalf("cluster.silent events = %v, want one", silent)
	}
	recovered := f.clusterEvents(t, "cluster.recovered")
	if len(recovered) != 1 {
		t.Fatalf("cluster.recovered events = %v, want one", recovered)
	}
	if seconds, ok := recovered[0]["silentSeconds"].(float64); !ok || seconds < 119 {
		t.Fatalf("cluster.recovered data = %v, want the gap of about 120 seconds", recovered[0])
	}
}

func TestHeartbeatAfterAGapOnAPausedClusterRecordsNoSilence(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	server := f.agentServer()
	server.recordCurrentHeartbeat(t.Context(), f.clusterID, healthyHeartbeat())
	f.setLastHeartbeat(t, time.Hour)
	if _, err := f.pool.Exec(
		t.Context(),
		`UPDATE clusters SET is_active = false WHERE id = $1`,
		f.clusterID,
	); err != nil {
		t.Fatal(err)
	}

	server.recordCurrentHeartbeat(t.Context(), f.clusterID, healthyHeartbeat())
	if silent := f.clusterEvents(t, "cluster.silent"); len(silent) != 0 {
		t.Fatalf("paused cluster recorded %v", silent)
	}
}

func TestHeartbeatTimeNeverMovesBackwards(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	server := f.agentServer()
	server.recordCurrentHeartbeat(t.Context(), f.clusterID, healthyHeartbeat())
	f.setLastHeartbeat(t, -time.Hour)
	ahead, _ := f.storedHeartbeat(t)

	server.recordCurrentHeartbeat(t.Context(), f.clusterID, healthyHeartbeat())
	if stored, _ := f.storedHeartbeat(t); stored.Before(ahead) {
		t.Fatalf("heartbeat time moved back from %v to %v", ahead, stored)
	}
}

func TestHeartbeatWaitsForAPauseThatIsCommitting(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	server := f.agentServer()
	server.recordCurrentHeartbeat(t.Context(), f.clusterID, healthyHeartbeat())
	f.setLastHeartbeat(t, time.Hour)
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	q := genDb.New(tx)
	if _, err = q.LockClusterLifecycle(t.Context(), f.clusterID); err != nil {
		t.Fatal(err)
	}
	if err = q.UpdateClusterLifecycle(t.Context(), genDb.UpdateClusterLifecycleParams{ID: f.clusterID}); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		server.recordCurrentHeartbeat(context.Background(), f.clusterID, healthyHeartbeat())
	}()
	dbtest.WaitForLockWaiters(t, f.pool, 1)
	if err = tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-done
	if silent := f.clusterEvents(t, "cluster.silent"); len(silent) != 0 {
		t.Fatalf("a cluster paused before the heartbeat read it recorded %v", silent)
	}
}

// recordCurrentHeartbeat records the heartbeat as the cluster's current stream does.
func (s *AgentServer) recordCurrentHeartbeat(ctx context.Context, clusterID uuid.UUID, heartbeat *agentv1.Heartbeat) {
	generation, err := s.queries.GetClusterSyncGeneration(ctx, clusterID)
	if err != nil {
		panic(err)
	}
	s.recordHeartbeat(ctx, clusterID, generation, heartbeat)
}

func TestASupersededStreamsHeartbeatIsIgnored(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	server := f.agentServer()
	server.recordCurrentHeartbeat(t.Context(), f.clusterID, healthyHeartbeat())
	stale, err := f.queries.GetClusterSyncGeneration(t.Context(), f.clusterID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.queries.BeginClusterSync(t.Context(), f.clusterID); err != nil {
		t.Fatal(err)
	}
	f.setLastHeartbeat(t, 2*ClusterSilentAfter(testHeartbeatInterval))
	before, _ := f.storedHeartbeat(t)

	server.recordHeartbeat(
		t.Context(), f.clusterID, stale, &agentv1.Heartbeat{Role: clusterv1.ClusterRole_CLUSTER_ROLE_ALL},
	)

	after, health := f.storedHeartbeat(t)
	if !after.Equal(before) || health != clusterHealthHealthy {
		t.Fatalf("heartbeat at %v (was %v), health %q, want the stored heartbeat unchanged", after, before, health)
	}
	if got := dbtest.InstallEventTypes(t, f.pool, f.clusterID); len(got) != 0 {
		t.Fatalf("cluster events = %v, want none", got)
	}
}

func TestAStreamTakeoverWaitsForAHeartbeatInFlight(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.agentServer().recordCurrentHeartbeat(t.Context(), f.clusterID, healthyHeartbeat())
	generation, err := f.queries.GetClusterSyncGeneration(t.Context(), f.clusterID)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err = genDb.New(tx).CreateClusterHeartbeat(t.Context(), genDb.CreateClusterHeartbeatParams{
		ID: f.clusterID, Generation: generation, HealthStatus: clusterHealthHealthy,
	}); err != nil {
		t.Fatal(err)
	}

	takeover := make(chan error, 1)
	go func() {
		_, beginErr := f.queries.BeginClusterSync(context.Background(), f.clusterID)
		takeover <- beginErr
	}()
	select {
	case err = <-takeover:
		t.Fatalf("stream takeover finished while a heartbeat was in flight: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if err = tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-takeover:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream takeover still waiting after the heartbeat committed")
	}
}

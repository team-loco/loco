package service

import (
	"context"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const moveCluster = `UPDATE clusters SET region = $2 WHERE id = $1`

func (f *deployFixture) markClusterUnhealthy(t *testing.T, clusterID uuid.UUID) {
	t.Helper()
	update := `UPDATE cluster_heartbeats SET health_status = 'unhealthy' WHERE cluster_id = $1`
	if _, err := f.pool.Exec(context.Background(), update, clusterID); err != nil {
		t.Fatalf("mark cluster unhealthy: %v", err)
	}
}

func listRegions(
	t *testing.T,
	server *ResourceServer,
	scopes []genDb.EntityScope,
	environmentID string,
) []*resourcev1.RegionInfo {
	t.Helper()
	ctx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{Scopes: scopes})
	resp, err := server.ListRegions(ctx, &resourcev1.ListRegionsRequest{EnvironmentId: environmentID})
	if err != nil {
		t.Fatalf("ListRegions %s: %v", environmentID, err)
	}
	return resp.GetRegions()
}

func TestListRegionsUsesTheSameEligibleClustersForEveryEnvironment(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.markClustersHealthy(t)
	f.markClusterUnhealthy(t, f.clusterID)
	dbtest.SeedRegion(t, f.pool, statusSecondRegion)
	if _, err := f.pool.Exec(t.Context(), moveCluster, f.clusterID, statusSecondRegion); err != nil {
		t.Fatal(err)
	}
	f.addRegionCluster(t)
	if _, err := f.pool.Exec(
		t.Context(), "UPDATE clusters SET volumes = true, volume_backups = region = $1", testRegion,
	); err != nil {
		t.Fatal(err)
	}
	staging := f.addStagingEnvironment(t)
	server := NewResourceServer(
		f.pool,
		f.queries,
		testServiceDefaults(),
		testClusterSilentAfter,
		limits.Defaults(),
		nil,
		nil,
		nil,
		nil,
	)
	scopes := f.workspaceReadScopes(t)

	production := listRegions(t, server, scopes, f.envID.String())
	if len(production) != 2 {
		t.Fatalf("production regions = %v, want both eligible regions including %s", production, testRegion)
	}
	if production[0].GetRegion() != testRegion || production[1].GetRegion() != statusSecondRegion {
		t.Fatalf("regions = %v, want both regions in code order", production)
	}
	for _, region := range production {
		if region.GetHealthStatus() != "healthy" ||
			region.GetAvailability() != resourcev1.RegionAvailability_REGION_AVAILABILITY_AVAILABLE {
			t.Fatalf("region = %v, want a healthy available worker", region)
		}
		if want := region.GetRegion() == testRegion; region.GetVolumeBackups() != want {
			t.Errorf("%s backs up volumes = %t, want %t", region.GetRegion(), region.GetVolumeBackups(), want)
		}
	}
	stagingRegions := listRegions(t, server, scopes, staging.String())
	if !slices.EqualFunc(
		production,
		stagingRegions,
		func(a, b *resourcev1.RegionInfo) bool { return proto.Equal(a, b) },
	) {
		t.Fatalf("staging regions = %v, want the same workers as production %v", stagingRegions, production)
	}

	resourceScopes := []genDb.EntityScope{
		{EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeAdmin},
	}
	denied := reqctx.WithPrincipal(context.Background(), reqctx.Principal{Scopes: resourceScopes})
	_, err := server.ListRegions(denied, &resourcev1.ListRegionsRequest{EnvironmentId: f.envID.String()})
	wantCode(t, err, connect.CodeNotFound)
}

func TestListRegionsReportsDegradedRegions(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.markClustersHealthy(t)
	server := NewResourceServer(
		f.pool,
		f.queries,
		testServiceDefaults(),
		testClusterSilentAfter,
		limits.Defaults(),
		nil,
		nil,
		nil,
		nil,
	)
	scopes := f.workspaceReadScopes(t)

	ctx := t.Context()
	update := `UPDATE cluster_heartbeats SET health_status = 'degraded' WHERE cluster_id = $1`
	if _, err := f.pool.Exec(ctx, update, f.clusterID); err != nil {
		t.Fatalf("mark default cluster degraded: %v", err)
	}

	regions := listRegions(t, server, scopes, f.envID.String())
	if len(regions) != 1 || regions[0].GetHealthStatus() != clusterHealthHealthy {
		t.Fatalf("regions with a healthy fallback = %v, want the healthy cluster", regions)
	}

	dbtest.SeedRegion(t, f.pool, statusSecondRegion)
	if _, err := f.pool.Exec(ctx, moveCluster, f.clusterID, statusSecondRegion); err != nil {
		t.Fatalf("move degraded cluster to its own region: %v", err)
	}
	regions = listRegions(t, server, scopes, f.envID.String())
	if len(regions) != 2 || regions[0].GetRegion() != testRegion {
		t.Fatalf("regions = %v, want the available region first and the offline region second", regions)
	}
	if regions[1].GetRegion() != statusSecondRegion ||
		regions[1].GetAvailability() != resourcev1.RegionAvailability_REGION_AVAILABILITY_OFFLINE {
		t.Fatalf("region = %v, want the unavailable region marked offline", regions[1])
	}

	if regions[1].GetHealthStatus() != clusterHealthDegraded {
		t.Fatalf("region = %v, want degraded health status", regions[1])
	}

	clusters, err := eligibleClusters(ctx, f.queries, testClusterSilentAfter, testPlatform)
	if err != nil {
		t.Fatal(err)
	}
	if _, found := clusterForRegion(clusters, statusSecondRegion); found {
		t.Fatalf("deploys land in %s, want no eligible cluster there", statusSecondRegion)
	}
}

func TestListRegionsReportsOfflineClusters(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.markClustersHealthy(t)
	server := NewResourceServer(
		f.pool,
		f.queries,
		testServiceDefaults(),
		testClusterSilentAfter,
		limits.Defaults(),
		nil,
		nil,
		nil,
		nil,
	)
	scopes := f.workspaceReadScopes(t)

	silent := `DELETE FROM cluster_heartbeats WHERE cluster_id = $1`
	if _, err := f.pool.Exec(t.Context(), silent, f.clusterID); err != nil {
		t.Fatal(err)
	}
	regions := listRegions(t, server, scopes, f.envID.String())
	if len(regions) != 1 ||
		regions[0].GetAvailability() != resourcev1.RegionAvailability_REGION_AVAILABILITY_AVAILABLE {
		t.Fatalf("regions = %v, want the available fallback cluster", regions)
	}

	dbtest.SeedRegion(t, f.pool, statusSecondRegion)
	if _, err := f.pool.Exec(t.Context(), moveCluster, f.clusterID, statusSecondRegion); err != nil {
		t.Fatal(err)
	}
	setHeartbeats(t, f.pool, time.Now().Add(-24*time.Hour), clusterHealthHealthy, f.clusterID)
	regions = listRegions(t, server, scopes, f.envID.String())
	if len(regions) != 2 || regions[0].GetRegion() != testRegion {
		t.Fatalf("regions = %v, want the available region first and the offline region second", regions)
	}
	if regions[1].GetRegion() != statusSecondRegion ||
		regions[1].GetAvailability() != resourcev1.RegionAvailability_REGION_AVAILABILITY_OFFLINE {
		t.Fatalf("region = %v, want the unavailable region marked offline", regions[1])
	}
}

func TestListRegionsReportsAFullRegionUntilItsClusterHasRoomAgain(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	server := NewResourceServer(
		f.pool,
		f.queries,
		testServiceDefaults(),
		testClusterSilentAfter,
		limits.Defaults(),
		nil,
		nil,
		nil,
		nil,
	)
	availability := func() resourcev1.RegionAvailability {
		t.Helper()
		regions := listRegions(t, server, f.workspaceReadScopes(t), f.envID.String())
		if len(regions) != 1 {
			t.Fatalf("regions = %v, want %s alone", regions, testRegion)
		}
		return regions[0].GetAvailability()
	}
	if got := availability(); got != resourcev1.RegionAvailability_REGION_AVAILABILITY_AVAILABLE {
		t.Fatalf("availability with room = %v, want available", got)
	}

	// 99m and 31Mi free on the nodes: below the smallest size of 100m and 32Mi.
	heartbeat := healthyHeartbeat()
	heartbeat.Capacity.Nodes = []*agentv1.NodeRoom{
		{Name: "cpu", Platform: testPlatform, CpuMillicoresFree: 99, MemoryBytesFree: 1 << 30, PodsFree: 10},
		{Name: "memory", Platform: testPlatform, CpuMillicoresFree: 4000, MemoryBytesFree: 31 << 20, PodsFree: 10},
	}
	f.agentServer().recordCurrentHeartbeat(t.Context(), f.clusterID, heartbeat)
	if got := availability(); got != resourcev1.RegionAvailability_REGION_AVAILABILITY_FULL {
		t.Fatalf("availability without room for the smallest replica = %v, want full", got)
	}

	heartbeat.Capacity.Nodes[0].CpuMillicoresFree = 100
	f.agentServer().recordCurrentHeartbeat(t.Context(), f.clusterID, heartbeat)
	if got := availability(); got != resourcev1.RegionAvailability_REGION_AVAILABILITY_AVAILABLE {
		t.Fatalf("availability after room freed = %v, want available", got)
	}
}

func TestListRegionsNamesTheClusterDeploysLandOn(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	server := NewResourceServer(
		f.pool,
		f.queries,
		testServiceDefaults(),
		testClusterSilentAfter,
		limits.Defaults(),
		nil,
		nil,
		nil,
		nil,
	)
	appsOnly := `UPDATE clusters SET role = 'apps' WHERE id = $1`
	if _, err := f.pool.Exec(t.Context(), appsOnly, f.clusterID); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		id     uuid.UUID
		name   string
		builds bool
	}{{f.clusterID, "c1", false}, {f.otherCluster, "c2", true}} {
		regions := listRegions(t, server, f.workspaceReadScopes(t), f.envID.String())
		clusters, err := eligibleClusters(t.Context(), f.queries, testClusterSilentAfter, testPlatform)
		if err != nil {
			t.Fatal(err)
		}
		eligible, found := clusterForRegion(clusters, testRegion)
		if !found || eligible.ID != want.id {
			t.Fatalf("deploys land on %s, want %s", eligible.ID, want.name)
		}
		cluster := &resourcev1.RegionCluster{Id: want.id.String(), Name: want.name, Builds: want.builds}
		if len(regions) != 1 || !proto.Equal(regions[0].GetCluster(), cluster) {
			t.Fatalf("regions = %v, want one region on cluster %v", regions, cluster)
		}
		f.markClusterUnhealthy(t, f.clusterID)
	}
}

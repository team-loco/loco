package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const roomNodeMemory = 4 << 30

// reportRoom sends a capacity report from the fixture cluster with one node per free CPU amount.
func (f *deployFixture) reportRoom(t *testing.T, freeCPU ...int64) {
	t.Helper()
	heartbeat := healthyHeartbeat()
	heartbeat.Capacity.Nodes = nil
	for i, cpu := range freeCPU {
		heartbeat.Capacity.Nodes = append(heartbeat.Capacity.Nodes, &agentv1.NodeRoom{
			Name: string(rune('a' + i)), Platform: testPlatform,
			CpuMillicoresFree: cpu, MemoryBytesFree: roomNodeMemory, PodsFree: 100,
		})
	}
	f.agentServer().recordCurrentHeartbeat(t.Context(), f.clusterID, heartbeat)
}

// deployReplicas deploys replicas of the test default size, 150m CPU and 192Mi memory, of the
// resource to the fixture cluster.
func (f *deployFixture) deployReplicas(resourceID uuid.UUID, replicas int32) error {
	ctx := context.Background()
	return withTx(ctx, f.pool, func(qtx *genDb.Queries) error {
		counts, err := f.counts(ctx, qtx)
		if err != nil {
			return err
		}
		params := f.paramsFor(f.clusterID)
		params.ResourceID, params.Replicas = resourceID, replicas
		_, err = recordTestDeployment(ctx, qtx, counts, params, staticSpec)
		return err
	})
}

func wantNoRoom(t *testing.T, err error, want string) {
	t.Helper()
	if !errors.Is(err, errNoRoom) {
		t.Fatalf("deploy = %v, want %v", err, errNoRoom)
	}
	wantCode(t, err, errNoRoom.Code())
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("refusal = %q, want it to say %q", err, want)
	}
}

func TestADeployThatFitsIsAdmitted(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.reportRoom(t, 300, 150)
	if err := f.deployReplicas(f.resourceID, 3); err != nil {
		t.Fatalf("deploy of 3 replicas onto room for 3: %v", err)
	}
	var replicas int32
	var cpu, memory int64
	if err := f.pool.QueryRow(t.Context(), `
SELECT admitted_replicas, admitted_cpu_millicores, admitted_memory_bytes FROM deployment_placements dp
JOIN deployments d ON d.id = dp.deployment_id WHERE d.resource_id = $1`, f.resourceID).
		Scan(&replicas, &cpu, &memory); err != nil {
		t.Fatal(err)
	}
	if replicas != 3 || cpu != 150 || memory != 192<<20 {
		t.Fatalf("admitted %d replicas of %dm and %d bytes, want 3 of 150m and 192Mi", replicas, cpu, memory)
	}
}

func TestADeployThatFitsOnlyInTheClusterSumIsRefused(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.reportRoom(t, 100, 100, 100)
	wantNoRoom(
		t,
		f.deployReplicas(f.resourceID, 1),
		"us-ca-1 has room right now for 0 of the 1 replicas the deployment starts at once, 150m CPU and 192Mi memory each",
	)
}

func TestTheRoomAdmittedSinceTheLastReportIsHeld(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	other := f.tenant.resource(t, f.workspaceID(t), "other", &resourcev1.ServiceSpec{
		Routing: &resourcev1.RoutingConfig{Port: new(int32(8080))},
	})
	f.reportRoom(t, 300)
	if err := f.deployReplicas(f.resourceID, 2); err != nil {
		t.Fatalf("first deploy: %v", err)
	}
	wantNoRoom(t, f.deployReplicas(other, 1), "room right now for 0 of the 1 replicas")

	// The next report already counts the first deploy's replicas in the room it reports.
	f.reportRoom(t, 150)
	if err := f.deployReplicas(other, 1); err != nil {
		t.Fatalf("deploy after a report that shows room: %v", err)
	}
}

func TestADeployToAClusterThatHasNotReportedItsRoomIsRefused(t *testing.T) {
	t.Parallel()
	f := newSilentDeployFixture(t)
	wantNoRoom(t, f.deployReplicas(f.resourceID, 1), "us-ca-1 has not reported its free room yet")
}

func TestARedeployNeedsRoomForTheReplicasItsRolloutAdds(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.reportRoom(t, 600)
	if err := f.deployReplicas(f.resourceID, 4); err != nil {
		t.Fatalf("first deploy: %v", err)
	}
	f.reportRoom(t, 0)
	wantNoRoom(t, f.deployReplicas(f.resourceID, 4), "for 0 of the 1 replicas")

	f.reportRoom(t, 150)
	if err := f.deployReplicas(f.resourceID, 4); err != nil {
		t.Fatalf("redeploy with room for one more replica: %v", err)
	}
}

func TestPlanAndApplyRefuseADeployThatDoesNotFit(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	file := planFileHeader + applyFileWorker
	f.reportRoom(t, 50)

	planned, err := plan(t, f, file, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	want := "not enough free room: us-ca-1 has room right now for 0 of the 1 replicas " +
		"the deployment starts at once, 100m CPU and 64Mi memory each"
	errs := planned.GetErrors()
	if len(errs) != 1 || errs[0].GetPath() != "regions."+testRegion || errs[0].GetMessage() != want {
		t.Fatalf("plan errors = %v, want %q at regions.us-ca-1", errs, want)
	}
	_, err = applyFile(t, f, file, applyOptions{}, f.applyScopes(t))
	refused := wantRefusal(t, err).GetErrors()
	if len(refused) != 1 || refused[0].GetMessage() != want {
		t.Fatalf("apply refusal = %v, want the plan's error", refused)
	}

	f.reportRoom(t, 100)
	if planned, err = plan(t, f, file, f.workspaceReadScopes(t)); err != nil || len(planned.GetErrors()) != 0 {
		t.Fatalf("plan with room = %v, %v, want no errors", planned.GetErrors(), err)
	}
	if _, err = applyFile(t, f, file, applyOptions{}, f.applyScopes(t)); err != nil {
		t.Fatalf("apply with room: %v", err)
	}
}

func TestPlanCountsTheRoomItsEarlierServicesTake(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	second := strings.ReplaceAll(strings.Replace(applyFileWorker, "domains: [worker.loco.test]\n    ", "", 1),
		applyWorker, "zworker")
	file := planFileHeader + applyFileWorker + second
	f.reportRoom(t, 150)

	planned, err := plan(t, f, file, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	errs := planned.GetErrors()
	if len(errs) != 1 || errs[0].GetService() != "zworker" ||
		!strings.Contains(errs[0].GetMessage(), "for 0 of the 1 replicas") {
		t.Fatalf("plan errors = %v, want only the second service refused", errs)
	}
}

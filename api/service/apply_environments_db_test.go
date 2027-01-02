package service

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
)

const (
	stagingWorkerDomain     = "worker-staging.loco.test"
	stagingPathPrefix       = "/staging"
	applyFileWorkerOverride = `  worker:
    image: nginx:1.27
    port: 8080
    domains: [worker.loco.test]
    env: { LOG_LEVEL: info }
    regions:
      us-ca-1: { cpu: 100m, memory: 64Mi, replicas: { min: 1, max: 1 } }
    environments:
      staging:
        routing: { pathPrefix: /staging }
        domains: [worker-staging.loco.test]
        env: { LOG_LEVEL: debug }
        regions:
          us-ca-1: { cpu: 250m, replicas: { max: 2 } }
`
	applyFileWorkerMoreReplicas = `  worker:
    image: nginx:1.27
    port: 8080
    regions:
      us-ca-1: { cpu: 100m, memory: 64Mi, replicas: { min: 1, max: 3 } }
`
)

func (f *deployFixture) prepareStaging(t *testing.T) uuid.UUID {
	t.Helper()
	stagingID := f.addStagingEnvironment(t)

	return stagingID
}

func wantCleanPlanIn(t *testing.T, f *deployFixture, environmentID uuid.UUID, file string) {
	t.Helper()
	again, err := planIn(t, f, environmentID, file, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(again.GetOperations()) != 0 || len(again.GetErrors()) != 0 {
		t.Fatalf("plan = %v, want no operations", again)
	}
}

func TestApplyKeepsTheValuesOfEachEnvironment(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	stagingID := f.prepareStaging(t)
	file := planFileHeader + applyFileWorkerOverride

	applyOK(t, f, file, applyOptions{})
	applyOK(t, f, file, applyOptions{environmentID: stagingID})

	if got := len(f.activeDeployments(t, f.envID)); got != 1 {
		t.Fatalf("production active deployments = %d, want 1", got)
	}
	if got := len(f.activeDeployments(t, stagingID)); got != 1 {
		t.Fatalf("staging active deployments = %d, want 1", got)
	}
	production := f.workerPayload(t, f.clusterID).AppSpec.ServiceSpec
	staging := f.workerPayloadIn(t, f.clusterID, stagingID).AppSpec.ServiceSpec
	if production.Resources.CPU != testRegionCPU || production.Deployment.Env["LOG_LEVEL"] != "info" ||
		production.Routing.HostName != applyWorkerDomain || production.Routing.PathPrefix == stagingPathPrefix {
		t.Fatalf("production spec = %+v, want the base values", production)
	}
	if staging.Resources.CPU != biggerCPU || staging.Resources.Replicas.Max != 2 ||
		staging.Deployment.Env["LOG_LEVEL"] != "debug" || staging.Routing.HostName != stagingWorkerDomain ||
		staging.Routing.PathPrefix != stagingPathPrefix {
		t.Fatalf("staging spec = %+v, want the staging overrides", staging)
	}
	wantCleanPlanIn(t, f, f.envID, file)
	wantCleanPlanIn(t, f, stagingID, file)

	applyOK(t, f, file, applyOptions{})
	if got := len(f.activeDeployments(t, stagingID)); got != 1 {
		t.Fatalf("staging active deployments = %d after a production re-apply, want 1", got)
	}
	wantCleanPlanIn(t, f, stagingID, file)
}

func TestDisablingAServiceInOneEnvironmentKeepsTheOther(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	stagingID := f.prepareStaging(t)
	file := planFileHeader + applyFileWorkerOverride
	applyOK(t, f, file, applyOptions{})
	applyOK(t, f, file, applyOptions{environmentID: stagingID})

	disabled := file + "        enabled: false\n"
	applyOK(t, f, disabled, applyOptions{environmentID: stagingID, confirmDestructive: true})
	if got := len(f.activeDeployments(t, stagingID)); got != 0 {
		t.Fatalf("staging active deployments = %d, want 0", got)
	}
	if got := len(f.activeDeployments(t, f.envID)); got != 1 {
		t.Fatalf("production active deployments = %d after staging disabled it, want 1", got)
	}
	wantCleanPlanIn(t, f, f.envID, disabled)
	err := f.deleteEnvironment(t, stagingID)
	wantCode(t, err, ErrEnvironmentInUse.Code())
	const want = "1 still deployed there"
	if !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "--env staging ") {
		t.Errorf("refusal = %q, want %q and the environment's slug", err, want)
	}
}

func (f *deployFixture) deleteEnvironment(t *testing.T, id uuid.UUID) error {
	t.Helper()
	server := NewEnvironmentServer(f.pool, f.queries, testKeys("k1"), limits.Defaults(), nil, nil)
	_, err := server.DeleteEnvironment(f.tenant.owner(t), &environmentv1.DeleteEnvironmentRequest{
		EnvironmentId: id.String(),
	})
	return err
}

func TestAnEnvironmentIsDeletableAfterItsFileDroppedAService(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	stagingID := f.prepareStaging(t)
	file := planFileHeader + applyFileWorkerOverride
	applyOK(t, f, file, applyOptions{})
	applyOK(t, f, file, applyOptions{environmentID: stagingID})

	replaced := planFileHeader + volumeService("replacement", "")
	applyOK(t, f, replaced, applyOptions{environmentID: stagingID, confirmDestructive: true})
	replacement, _ := f.resourceByName(t, "replacement")
	if err := f.queries.DeleteResource(t.Context(), replacement.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.environmentDeploymentCount(t, stagingID); got != 1 {
		t.Fatalf("staging keeps %d deployments of the dropped service, want 1", got)
	}
	worker := f.workerResource(t)
	dropped, err := f.queries.GetResourceEnvironmentPlacement(t.Context(), genDb.GetResourceEnvironmentPlacementParams{
		ResourceID: worker.ID, EnvironmentID: stagingID, ClusterID: f.clusterID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.deleteEnvironment(t, stagingID); err != nil {
		t.Fatalf("delete staging: %v", err)
	}
	if !slices.ContainsFunc(f.pendingMessages(t), func(msg *agentv1.SyncResponse) bool {
		return msg.GetDelete().GetPlacementId() == dropped.ID.String()
	}) {
		t.Fatal("the cluster is not sent the removal of the dropped service")
	}
	f.acknowledgeTombstones(t, stagingID)
	if got := len(f.activeDeployments(t, f.envID)); got != 1 {
		t.Fatalf("production active deployments = %d, want 1", got)
	}
}

func TestApplyInTwoEnvironmentsDoNotDeadlock(t *testing.T) {
	for _, productionFirst := range []bool{true, false} {
		t.Run("production first "+strconv.FormatBool(productionFirst), func(t *testing.T) {
			f := newDeployFixture(t)
			f.prepareApply(t)
			stagingID := f.prepareStaging(t)
			applyOK(t, f, planFileHeader+applyFileWorkerOverride, applyOptions{})
			applyOK(t, f, planFileHeader+applyFileWorkerOverride, applyOptions{environmentID: stagingID})
			worker, _ := f.resourceByName(t, applyWorker)
			f.resourceID = worker.ID
			f.useLockTimeout(t)
			release := f.holdResourceLock(t)

			order := []uuid.UUID{f.envID, stagingID}
			if !productionFirst {
				slices.Reverse(order)
			}
			file := planFileHeader + applyFileWorkerMoreReplicas
			errs := make([]error, len(order))
			writers := make([]func(), len(order))
			for i, environmentID := range order {
				opts := applyOptions{revision: f.revision(t, environmentID), environmentID: environmentID}
				writers[i] = func() { _, errs[i] = applyFile(t, f, file, opts, f.adminScopes(t)) }
			}
			var wg sync.WaitGroup
			f.queueBehindGate(t, &wg, writers...)
			release()
			wg.Wait()

			for _, err := range errs {
				if err != nil && wireCode(err) != connect.CodeFailedPrecondition {
					t.Fatalf("Apply = %v, want success or a stale-revision refusal", err)
				}
			}
			active, err := listLiveDeploymentsForResource(context.Background(), f.queries, worker.ID)
			if err != nil {
				t.Fatalf("list deployments: %v", err)
			}
			environments := map[uuid.UUID]bool{}
			for _, deployment := range active {
				environments[deployment.EnvironmentID] = true
			}
			if !environments[f.envID] || !environments[stagingID] {
				t.Fatalf("active deployments = %+v, want both environments running", active)
			}
		})
	}
}

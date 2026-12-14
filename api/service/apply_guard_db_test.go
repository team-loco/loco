package service

import (
	"context"
	"errors"
	"maps"
	"strconv"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
)

const (
	movedDigest        = "sha256:9999999999999999999999999999999999999999999999999999999999999999"
	applyFileImageOnly = `  worker:
    image: nginx:1.27
    port: 8080
    regions:
      us-ca-1: { cpu: 100m, memory: 64Mi, replicas: { min: 1, max: 1 } }
`
	emptyServicesFile = "version: 1\npartial: web\nservices: {}\n"
	guardWorker       = "worker"
	lockTimeout       = 2 * time.Second
)

func (f *deployFixture) setPartial(t *testing.T, name, partial string) {
	t.Helper()
	update := `UPDATE resources SET partial = $2 WHERE slug = $1`
	if _, err := f.pool.Exec(context.Background(), update, name, partial); err != nil {
		t.Fatalf("set partial of %s: %v", name, err)
	}
}

func (f *deployFixture) useLockTimeout(t *testing.T) {
	t.Helper()
	cfg := f.pool.Config()
	cfg.ConnConfig.RuntimeParams["lock_timeout"] = strconv.FormatInt(lockTimeout.Milliseconds(), 10)
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("pool with lock timeout: %v", err)
	}
	t.Cleanup(pool.Close)
	f.pool = pool
	f.queries = genDb.New(pool)
}

func TestApplyRefusesAnImageTagThatMovedSinceThePlan(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	file := planFileHeader + applyFileImageOnly
	resolver := &fakeResolver{digest: testDigest}
	server := NewPlanServer(
		f.pool,
		f.queries,
		resolver,
		testRegistryHost,
		testServiceDefaults(),
		testSecretConfig(),
		testClusterSilentAfter,
		limits.Defaults(),
		nil,
		nil,
		BuildConfig{},
		nil,
		BucketConfig{},
	)
	readCtx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{Scopes: f.workspaceReadScopes(t)})
	planned, err := server.Plan(readCtx, &planv1.PlanRequest{
		File:          []byte(file),
		EnvironmentId: f.envID.String(),
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	reviewed := planned.GetImages()
	if len(reviewed) != 1 {
		t.Fatalf("plan images = %v, want the one reference", reviewed)
	}

	resolver.digest = movedDigest
	writeCtx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{Scopes: f.applyScopes(t)})
	_, err = server.Apply(writeCtx, &planv1.ApplyRequest{
		File:          []byte(file),
		EnvironmentId: f.envID.String(),
		Revision:      planned.GetRevision(),
		Images:        reviewed,
	})
	refusal := wantRefusal(t, err)
	if maps.Equal(refusal.GetImages(), reviewed) || len(refusal.GetImages()) != 1 {
		t.Fatalf("refusal images = %v, want the moved digest", refusal.GetImages())
	}
	if f.hasResource(t, guardWorker) {
		t.Fatal("worker was created from a tag that moved since the plan")
	}
}

func TestApplyOfAnEmptyServicesMapDeletesOnlyThePartialsServices(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	f.addResource(t, planOld, planPartial)
	f.addResource(t, planTheirs, planOtherPartial)

	planned, err := plan(t, f, emptyServicesFile, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	ops := planned.GetOperations()
	if len(ops) != 1 || ops[0].GetService() != planOld ||
		ops[0].GetKind() != planv1.PlanOperationKind_PLAN_OPERATION_KIND_DELETE {
		t.Fatalf("operations = %v, want only the delete of %s", ops, planOld)
	}

	_, err = applyFile(t, f, emptyServicesFile, applyOptions{}, f.adminScopes(t))
	wantRefusal(t, err)
	if !f.hasResource(t, planOld) {
		t.Fatal("old was deleted without confirmation")
	}

	if _, err := applyFile(
		t,
		f,
		emptyServicesFile,
		applyOptions{confirmDestructive: true},
		f.adminScopes(t),
	); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if f.hasResource(t, planOld) {
		t.Fatal("old survived the confirmed apply")
	}
	if !f.hasResource(t, planTheirs) || !f.hasResource(t, planSvc) {
		t.Fatal("the apply deleted a service the partial does not own")
	}
}

func TestApplyCommitsNothingForInvalidValues(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	start := f.revision(t, f.envID)
	f.prepareApply(t)
	file := planFileHeader + `  worker:
    port: 8080
    regions:
      us-ca-1: { cpu: invalid, memory: 64Mi, replicas: { min: 1, max: 20 } }
`
	_, err := applyFile(t, f, file, applyOptions{}, f.applyScopes(t))
	refusal := wantRefusal(t, err)
	if len(refusal.GetErrors()) != 1 || refusal.GetErrors()[0].GetPath() != "regions.us-ca-1" {
		t.Fatalf("errors = %v, want the region's values refused", refusal.GetErrors())
	}
	if f.hasResource(t, guardWorker) {
		t.Fatal("worker was created with invalid values")
	}
	if rev := f.revision(t, f.envID); rev != start {
		t.Fatalf("revision = %d, want %d", rev, start)
	}
}

func TestApplyDeleteInOneEnvironmentKeepsTheOther(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	f.setPartial(t, planSvc, planPartial)
	stagingID := f.addStagingEnvironment(t)

	ctx := context.Background()
	if _, err := f.deploy(ctx, staticSpec); err != nil {
		t.Fatalf("deploy production: %v", err)
	}
	staging := f.paramsFor(f.otherCluster)
	staging.EnvironmentID = stagingID
	err := withTx(ctx, f.pool, func(qtx *genDb.Queries) error {
		counts, deployErr := f.counts(ctx, qtx)
		if deployErr != nil {
			return deployErr
		}
		_, deployErr = recordTestDeployment(ctx, qtx, counts, staging, staticSpec)
		return deployErr
	})
	if err != nil {
		t.Fatalf("deploy staging: %v", err)
	}

	confirmed := applyOptions{confirmDestructive: true}
	if _, applyErr := applyFile(t, f, emptyServicesFile, confirmed, f.adminScopes(t)); applyErr != nil {
		t.Fatalf("Apply: %v", applyErr)
	}
	if !f.hasResource(t, planSvc) {
		t.Fatal("the production apply deleted the service staging still runs")
	}
	if got := len(f.activeDeployments(t, f.envID)); got != 0 {
		t.Fatalf("production active deployments = %d, want 0", got)
	}
	if got := len(f.activeDeployments(t, stagingID)); got != 1 {
		t.Fatalf("staging active deployments = %d, want 1", got)
	}
	again, err := plan(t, f, emptyServicesFile, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan after apply: %v", err)
	}
	if len(again.GetOperations()) != 0 {
		t.Fatalf("operations after apply = %v, want none", again.GetOperations())
	}
}

// A deploy to staging that commits after the production plan was read, but before the apply
// locks the resource, leaves the service running in staging.
func TestApplyDeleteKeepsAServiceAnotherEnvironmentStartedAfterThePlan(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	f.setPartial(t, planSvc, planPartial)
	stagingID := f.addStagingEnvironment(t)
	ctx := context.Background()
	if _, err := f.deploy(ctx, staticSpec); err != nil {
		t.Fatalf("deploy production: %v", err)
	}

	// A writer that holds only the resource lock deploys to staging.
	writer, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rollbackOnCleanup(t, writer)
	qtx := genDb.New(writer)
	if err = lockResource(ctx, qtx, f.resourceID); err != nil {
		t.Fatal(err)
	}
	var applied sync.WaitGroup
	var applyErr error
	applied.Go(func() {
		_, applyErr = applyFile(t, f, emptyServicesFile, applyOptions{confirmDestructive: true}, f.adminScopes(t))
	})
	dbtest.WaitForLockWaiters(t, f.pool, 1)
	staging := f.paramsFor(f.otherCluster)
	staging.EnvironmentID = stagingID
	counts, err := f.counts(ctx, qtx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = recordTestDeployment(ctx, qtx, counts, staging, staticSpec); err != nil {
		t.Fatalf("deploy staging: %v", err)
	}
	if err = writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	applied.Wait()

	if applyErr != nil {
		t.Fatalf("Apply: %v", applyErr)
	}
	if !f.hasResource(t, planSvc) {
		t.Fatal("the production apply deleted the service staging started running")
	}
	if got := len(f.activeDeployments(t, stagingID)); got != 1 {
		t.Fatalf("staging active deployments = %d, want 1", got)
	}
}

// holdResourceLock locks the resource row in its own transaction until the returned function
// runs, so writers that need the row line up behind it in the order their lock protocol takes.
func (f *deployFixture) holdResourceLock(t *testing.T) func() {
	t.Helper()
	ctx := context.Background()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin gate: %v", err)
	}
	// A test that fails while the gate is held still releases it, so cleanup can close the pool.
	t.Cleanup(func() {
		if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("release gate: %v", err)
		}
	})
	if _, err := tx.Exec(ctx, `SELECT id FROM resources WHERE id = $1 FOR UPDATE`, f.resourceID); err != nil {
		t.Fatalf("lock resource: %v", err)
	}
	return func() {
		if err := tx.Rollback(ctx); err != nil {
			t.Errorf("release gate: %v", err)
		}
	}
}

// queueBehindGate queues the writers at the held lock in the given order.
func (f *deployFixture) queueBehindGate(t *testing.T, wg *sync.WaitGroup, writers ...func()) {
	t.Helper()
	for i, writer := range writers {
		wg.Go(writer)
		dbtest.WaitForLockWaiters(t, f.pool, i+1)
	}
}

func TestApplyAndTransferPartialDoNotDeadlock(t *testing.T) {
	for _, applyFirst := range []bool{true, false} {
		t.Run("apply first "+strconv.FormatBool(applyFirst), func(t *testing.T) {
			f := newDeployFixture(t)
			f.prepareApply(t)
			f.setPartial(t, planSvc, planPartial)
			f.useLockTimeout(t)
			release := f.holdResourceLock(t)

			var applyErr, transferErr error
			apply := func() {
				_, applyErr = applyFile(
					t,
					f,
					emptyServicesFile,
					applyOptions{confirmDestructive: true},
					f.adminScopes(t),
				)
			}
			transfer := func() { transferErr = transferPartial(t, f, planOtherPartial) }
			var wg sync.WaitGroup
			if applyFirst {
				f.queueBehindGate(t, &wg, apply, transfer)
			} else {
				f.queueBehindGate(t, &wg, transfer, apply)
			}
			release()
			wg.Wait()

			if applyErr != nil && wireCode(applyErr) != connect.CodeFailedPrecondition {
				t.Fatalf("Apply = %v, want success or a stale-revision refusal", applyErr)
			}
			if transferErr != nil && wireCode(transferErr) != connect.CodeNotFound {
				t.Fatalf("TransferPartial = %v, want success or not found after the delete", transferErr)
			}
		})
	}
}

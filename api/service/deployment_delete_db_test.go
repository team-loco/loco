package service

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

func (f *deployFixture) deploymentWriter(t *testing.T) (*DeploymentServer, context.Context) {
	t.Helper()
	server := NewDeploymentServer(
		f.pool,
		f.queries,
		&fakeResolver{digest: testDigest},
		testRegistryHost,
		testServiceDefaults(),
		testClusterSilentAfter,
		testMaxPlacementBytes,
		limits.Defaults(),
		nil,
	)
	scopes := []genDb.EntityScope{
		{EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeWrite},
	}
	return server, reqctx.WithPrincipal(
		t.Context(),
		reqctx.Principal{ActorType: genDb.DeploymentActorTypeUser, Method: genDb.DeploymentMethodWeb, Scopes: scopes},
	)
}

func TestDeletingRunningDeploymentFinalizesItsStatus(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	created, err := createTestDeployment(t, f, sameRegionSpec)
	if err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	deploymentID := uuid.MustParse(created.GetDeploymentId())
	if status := f.deploymentStatus(t, deploymentID); status != genDb.DeploymentStatusRunning {
		t.Fatalf("status before delete = %s, want running", status)
	}
	server, ctx := f.deploymentWriter(t)
	_, err = server.DeleteDeployment(ctx, &deploymentv1.DeleteDeploymentRequest{DeploymentId: deploymentID.String()})
	if err != nil {
		t.Fatal(err)
	}
	wantEnvironmentRecord(t, f, f.resourceID, f.envID, audit.DeploymentDeleted)
	if status := f.deploymentStatus(t, deploymentID); status != genDb.DeploymentStatusCanceled {
		t.Fatalf("status after delete = %s, want canceled", status)
	}
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatal(err)
	}
	p := f.placement(t, f.clusterID)
	report := &agentv1.PlacementStatus{
		PlacementId: p.ID.String(), ObservedRevision: p.DesiredRevision, Available: true, Healthy: true, Deployed: true,
	}
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, report)
	if got := f.deploymentStatus(t, deploymentID); got != genDb.DeploymentStatusCanceled {
		t.Fatalf("deleted deployment changed to %s", got)
	}
}

func TestDeletingAStoppedDeploymentRecordsItAndKeepsItFailed(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	deploymentID := f.deployAs(t, genDb.DeploymentActorTypeUser, f.userID)
	f.reportStatus(t, stoppedReport())
	if status := f.deploymentStatus(t, deploymentID); status != genDb.DeploymentStatusFailed {
		t.Fatalf("status before delete = %s, want failed", status)
	}
	server, ctx := f.deploymentWriter(t)
	_, err := server.DeleteDeployment(ctx, &deploymentv1.DeleteDeploymentRequest{DeploymentId: deploymentID.String()})
	if err != nil {
		t.Fatal(err)
	}
	wantEnvironmentRecord(t, f, f.resourceID, f.envID, audit.DeploymentDeleted)
	if status := f.deploymentStatus(t, deploymentID); status != genDb.DeploymentStatusFailed {
		t.Fatalf("status after delete = %s, want failed", status)
	}
}

func TestDeletingSupersededDeploymentPreservesConcurrentReplacement(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	original, err := createTestDeployment(t, f, sameRegionSpec)
	if err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	server, ctx := f.deploymentWriter(t)
	release := sync.OnceFunc(f.holdResourceLock(t))
	t.Cleanup(release)
	type createResult struct {
		response *deploymentv1.CreateDeploymentResponse
		err      error
	}
	created := make(chan createResult, 1)
	go func() {
		service := imageService()
		response, createErr := server.CreateDeployment(
			ctx,
			&deploymentv1.CreateDeploymentRequest{
				ResourceId:    f.resourceID.String(),
				EnvironmentId: f.envID.String(),
				Regions:       []string{testRegion},
				Spec: &deploymentv1.DeploymentSpec{
					Spec: &deploymentv1.DeploymentSpec_Service{Service: service},
				},
			},
		)
		created <- createResult{response: response, err: createErr}
	}()
	dbtest.WaitForLockWaiters(t, f.pool, 1)
	deleted := make(chan error, 1)
	go func() {
		_, deleteErr := server.DeleteDeployment(
			ctx,
			&deploymentv1.DeleteDeploymentRequest{DeploymentId: original.GetDeploymentId()},
		)
		deleted <- deleteErr
	}()
	dbtest.WaitForLockWaiters(t, f.pool, 2)
	release()
	replacement := <-created
	if replacement.err != nil {
		t.Fatal(replacement.err)
	}
	if err = <-deleted; err != nil {
		t.Fatal(err)
	}
	placement := f.placement(t, f.clusterID)
	if placement.DesiredDeleted || placement.DeploymentID == nil ||
		placement.DeploymentID.String() != replacement.response.GetDeploymentId() {
		t.Fatalf(
			"deleting superseded deployment removed replacement placement: deleted=%v deployment=%v; want %s",
			placement.DesiredDeleted,
			placement.DeploymentID,
			replacement.response.GetDeploymentId(),
		)
	}
	_, err = server.DeleteDeployment(
		ctx,
		&deploymentv1.DeleteDeploymentRequest{DeploymentId: replacement.response.GetDeploymentId()},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !f.placement(t, f.clusterID).DesiredDeleted {
		t.Fatal("deleting the current deployment did not mark its placement deleted")
	}
}

package service

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect/v2/connectinprocess"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/pgnotify"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	"github.com/team-loco/loco/gen/go/loco/agent/v1/agentv1connect"
)

func (f *deployFixture) agentServer() *AgentServer {
	agentConfig := testAgentConfig()
	return NewAgentServer(
		f.pool,
		f.queries,
		&fakeResolver{digest: testDigest},
		nil,
		nil,
		nil,
		testHeartbeatInterval,
		agentConfig,
	)
}

func applied(placementID uuid.UUID, revision int64) *agentv1.Applied {
	return &agentv1.Applied{PlacementId: placementID.String(), Revision: revision}
}

func TestLateAckNeverAcksNewerRevision(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := context.Background()
	server := f.agentServer()

	if _, err := f.deploy(ctx, staticSpec); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	second, err := f.deploy(ctx, staticSpec)
	if err != nil {
		t.Fatalf("second deploy: %v", err)
	}
	p := f.placement(t, f.clusterID)

	server.recordApplied(ctx, f.clusterID, applied(p.ID, 1))
	if got := f.placement(t, f.clusterID); got.AppliedRevision != 0 {
		t.Fatalf("applied revision after a late ack = %d, want 0", got.AppliedRevision)
	}
	if status := f.deploymentStatus(t, second); status != genDb.DeploymentStatusDeploying {
		t.Fatalf("deployment status after a late ack = %s, want pending", status)
	}

	server.recordApplied(ctx, f.otherCluster, applied(p.ID, 2))
	if got := f.placement(t, f.clusterID); got.AppliedRevision != 0 {
		t.Fatal("an ack from another cluster was accepted")
	}

	server.recordApplied(ctx, f.clusterID, applied(p.ID, 2))
	if got := f.placement(t, f.clusterID); got.AppliedRevision != 2 {
		t.Fatalf("applied revision = %d, want 2", got.AppliedRevision)
	}
	if status := f.deploymentStatus(t, second); status != genDb.DeploymentStatusDeploying {
		t.Fatalf("deployment status = %s, want deploying", status)
	}
}

func TestApplyErrorFailsDeploymentOnlyWhenNotRetrying(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := context.Background()
	server := f.agentServerRetrying(1, testApplyRetryDelay)

	id, err := f.deploy(ctx, staticSpec)
	if err != nil {
		t.Fatalf("deploy: %v", err)
	}
	p := f.placement(t, f.clusterID)

	server.recordApplied(ctx, f.clusterID, &agentv1.Applied{
		PlacementId: p.ID.String(), Revision: 1, Error: "conflict", Retrying: true,
	})
	got := f.placement(t, f.clusterID)
	if got.AppliedError == nil || *got.AppliedError != "conflict" {
		t.Fatalf("applied error = %v, want conflict", got.AppliedError)
	}
	if status := f.deploymentStatus(t, id); status != genDb.DeploymentStatusDeploying {
		t.Fatalf("deployment status while retrying = %s, want pending", status)
	}

	server.recordApplied(ctx, f.clusterID, &agentv1.Applied{
		PlacementId: p.ID.String(), Revision: 1, Error: "invalid spec",
	})
	if status := f.deploymentStatus(t, id); status != genDb.DeploymentStatusFailed {
		t.Fatalf("deployment status = %s, want failed", status)
	}
	if got := f.placement(t, f.clusterID); got.AppliedRevision != 0 {
		t.Fatalf("a failed apply advanced the applied revision to %d", got.AppliedRevision)
	}
}

func TestDeletedPlacementIsKeptUntilTheDeleteIsAcked(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := context.Background()
	server := f.agentServer()

	if _, err := f.deploy(ctx, staticSpec); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	p := f.placement(t, f.clusterID)
	server.recordApplied(ctx, f.clusterID, applied(p.ID, 1))

	err := withTx(ctx, f.pool, func(qtx *genDb.Queries) error {
		if removeErr := removeResourcePlacements(ctx, qtx, f.resourceID); removeErr != nil {
			return removeErr
		}
		return qtx.DeleteResource(ctx, f.resourceID)
	})
	if err != nil {
		t.Fatalf("delete resource: %v", err)
	}

	tombstone := f.placement(t, f.clusterID)
	if !tombstone.DesiredDeleted || tombstone.DesiredSpec != nil || tombstone.DesiredRevision != 2 {
		t.Fatalf("tombstone = deleted %v spec %q rev %d", tombstone.DesiredDeleted, tombstone.DesiredSpec,
			tombstone.DesiredRevision)
	}
	if tombstone.DeploymentID != nil {
		t.Fatalf("tombstone still references deployment %v", *tombstone.DeploymentID)
	}

	server.recordApplied(ctx, f.clusterID, applied(p.ID, 1))
	if n := f.count(t, `SELECT count(*) FROM placements WHERE resource_id = $1`); n != 1 {
		t.Fatal("a stale ack removed the tombstone")
	}

	server.recordApplied(ctx, f.clusterID, applied(p.ID, 2))
	if n := f.count(t, `SELECT count(*) FROM placements WHERE resource_id = $1`); n != 0 {
		t.Fatal("tombstone not removed after the delete was acked")
	}
}

func TestLateDeleteReportsPreserveReenabledAndRecreatedPlacements(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	server := f.agentServer()
	deploy := func() genDb.Placement {
		t.Helper()
		if _, err := f.deploy(ctx, staticSpec); err != nil {
			t.Fatal(err)
		}
		return f.placement(t, f.clusterID)
	}
	stop := func() genDb.Placement {
		t.Helper()
		if err := withTx(ctx, f.pool, func(qtx *genDb.Queries) error {
			return removePlacement(ctx, qtx, f.resourceID, f.envID, f.clusterID)
		}); err != nil {
			t.Fatal(err)
		}
		return f.placement(t, f.clusterID)
	}
	original := deploy()
	deleted := stop()
	reenabled := deploy()
	if reenabled.ID != original.ID || reenabled.DesiredRevision <= deleted.DesiredRevision {
		t.Fatalf("reenabled placement = %+v, want a newer revision of %s", reenabled, original.ID)
	}
	server.recordApplied(ctx, f.clusterID, applied(deleted.ID, deleted.DesiredRevision))
	if got := f.placement(t, f.clusterID); got.ID != reenabled.ID || got.DesiredDeleted || got.AppliedRevision != 0 {
		t.Fatalf("late delete report changed the reenabled placement: %+v", got)
	}
	deleted = stop()
	server.recordApplied(ctx, f.clusterID, applied(deleted.ID, deleted.DesiredRevision))
	recreated := deploy()
	if recreated.ID == original.ID {
		t.Fatal("acknowledged deletion did not release the placement identity")
	}
	server.recordApplied(ctx, f.clusterID, applied(deleted.ID, deleted.DesiredRevision))
	if got := f.placement(t, f.clusterID); got.ID != recreated.ID || got.DesiredDeleted || got.AppliedRevision != 0 {
		t.Fatalf("late delete report changed the recreated placement: %+v", got)
	}
}

func TestStatusAtAnOlderRevisionDoesNotMoveTheDeployment(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := context.Background()
	server := f.agentServer()

	if _, err := f.deploy(ctx, staticSpec); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	second, err := f.deploy(ctx, staticSpec)
	if err != nil {
		t.Fatalf("second deploy: %v", err)
	}
	p := f.placement(t, f.clusterID)

	ready := func(revision int64) *agentv1.PlacementStatus {
		return &agentv1.PlacementStatus{
			PlacementId:      p.ID.String(),
			ObservedRevision: revision,
			Available:        true,
			Healthy:          true,
			Deployed:         true,
			ReadyReplicas:    1,
		}
	}

	server.recordStatus(ctx, f.clusterID, 0, ready(1))
	if status := f.deploymentStatus(t, second); status != genDb.DeploymentStatusDeploying {
		t.Fatalf("deployment status after an old-revision report = %s, want pending", status)
	}

	server.recordStatus(ctx, f.clusterID, 0, ready(2))
	if status := f.deploymentStatus(t, second); status != genDb.DeploymentStatusRunning {
		t.Fatalf("deployment status = %s, want running", status)
	}

	server.recordStatus(ctx, f.clusterID, 0, &agentv1.PlacementStatus{PlacementId: p.ID.String(), ObservedRevision: 1})
	if got := f.placement(t, f.clusterID); got.ObservedRevision != 2 || got.ReadyReplicas != 1 {
		t.Fatalf("an older report overwrote the status: observed %d ready %v", got.ObservedRevision, got.ReadyReplicas)
	}
}

func TestInventoryResendsOnlyWhatDiffers(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := context.Background()
	server := f.agentServer()

	if _, err := f.deploy(ctx, staticSpec); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	p := f.placement(t, f.clusterID)

	var sent []*agentv1.SyncResponse
	session := newSyncSession(server, f.clusterID, skipKeptWorkspaces(func(msg *agentv1.SyncResponse) error {
		sent = append(sent, msg)
		return nil
	}))

	unknown := uuid.NewString()
	err := session.reconcileInventory(ctx, &agentv1.Inventory{Entries: []*agentv1.InventoryEntry{
		{PlacementId: unknown, Revision: 9},
	}})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(sent) != 1 || sent[0].GetApply().GetPlacementId() != p.ID.String() {
		t.Fatalf("sent %v, want one Apply for the missing placement", sent)
	}

	sent = nil
	err = session.reconcileInventory(ctx, &agentv1.Inventory{Entries: []*agentv1.InventoryEntry{
		{PlacementId: p.ID.String(), Revision: 1},
	}})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(sent) != 0 {
		t.Fatalf("sent %v for an in-sync placement", sent)
	}
	if got := f.placement(t, f.clusterID); got.AppliedRevision != 1 {
		t.Fatalf("inventory did not record the applied revision: %d", got.AppliedRevision)
	}

	if n := f.count(t, `SELECT count(*) FROM placements WHERE resource_id = $1`); n != 1 {
		t.Fatal("an unknown inventory entry changed the placements")
	}

	err = withTx(ctx, f.pool, func(qtx *genDb.Queries) error {
		return removePlacement(ctx, qtx, f.resourceID, f.envID, f.clusterID)
	})
	if err != nil {
		t.Fatalf("remove placement: %v", err)
	}
	sent = nil
	if err := session.reconcileInventory(ctx, &agentv1.Inventory{}); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(sent) != 1 || sent[0].GetDelete().GetRevision() != 2 {
		t.Fatalf("sent %v, want a Delete at revision 2", sent)
	}
}

func startSyncServer(t *testing.T, f *deployFixture) agentv1connect.AgentServiceClient {
	t.Helper()
	return startSyncServerWithSources(t, f, nil)
}

func startSyncServerWithSources(
	t *testing.T,
	f *deployFixture,
	sources SourceBucket,
) agentv1connect.AgentServiceClient {
	t.Helper()
	return startSyncServerWithConfig(t, f, sources, testAgentConfig())
}

func startSyncServerWithConfig(
	t *testing.T,
	f *deployFixture,
	sources SourceBucket,
	cfg AgentConfig,
) agentv1connect.AgentServiceClient {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	poolConfig := f.pool.Config()
	notifier := pgnotify.New(poolConfig.ConnConfig, "placements", 200*time.Millisecond)
	if err := notifier.Connect(ctx); err != nil {
		t.Fatalf("start notifier: %v", err)
	}
	go notifier.Run(ctx)
	return serveSync(f, notifier, sources, cfg)
}

func serveSync(
	f *deployFixture,
	notifier *pgnotify.Notifier,
	sources SourceBucket,
	cfg AgentConfig,
) agentv1connect.AgentServiceClient {
	server := NewAgentServer(
		f.pool,
		f.queries,
		&fakeResolver{digest: testDigest},
		notifier,
		sources,
		nil,
		testHeartbeatInterval,
		cfg,
	)
	rpcServer := connect.NewServer()
	agentv1connect.RegisterAgentServiceHandler(rpcServer, server)
	transport := connectinprocess.New(rpcServer)
	return agentv1connect.NewAgentServiceClient(connect.NewClient(transport))
}

type syncResult struct {
	msg *agentv1.SyncResponse
	err error
}

func openSync(
	ctx context.Context,
	t *testing.T,
	client agentv1connect.AgentServiceClient,
	clusterID uuid.UUID,
) <-chan syncResult {
	t.Helper()
	return openSyncWithAssertion(ctx, t, client, testAssertion(t, clusterID))
}

func openSyncWithAssertion(
	ctx context.Context,
	t *testing.T,
	client agentv1connect.AgentServiceClient,
	assertion string,
) <-chan syncResult {
	t.Helper()
	ctx, info := connect.NewClientContext(ctx)
	info.RequestHeader().Set("Authorization", "Bearer "+assertion)
	stream, err := client.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	inventory := &agentv1.SyncRequest{
		Message: &agentv1.SyncRequest_InventoryChunk{InventoryChunk: &agentv1.Inventory{Complete: true}},
	}
	if err := stream.Send(inventory); err != nil {
		t.Fatalf("send inventory: %v", err)
	}
	results := make(chan syncResult, 16)
	go func() {
		for {
			msg, err := stream.Receive()
			// Every inventory answers with the kept workspaces; their tests read them from the session.
			if msg.GetKeepWorkspaces() != nil {
				continue
			}
			results <- syncResult{msg: msg, err: err}
			if err != nil {
				return
			}
		}
	}()
	return results
}

func nextResult(t *testing.T, results <-chan syncResult) syncResult {
	t.Helper()
	select {
	case r := <-results:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the sync stream")
	}
	return syncResult{}
}

func TestSyncStreamDeliversChangesAndYieldsToANewerStream(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := startSyncServer(t, f)
	ctx := t.Context()

	first := openSync(ctx, t, client, f.clusterID)
	select {
	case r := <-first:
		t.Fatalf("unexpected message before any deploy: %v", r)
	case <-time.After(300 * time.Millisecond):
	}

	if _, err := f.deploy(ctx, staticSpec); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	got := nextResult(t, first)
	if got.err != nil || got.msg.GetApply().GetRevision() != 1 {
		t.Fatalf("first stream got %v, %v; want an Apply at revision 1", got.msg, got.err)
	}

	second := openSync(ctx, t, client, f.clusterID)
	got = nextResult(t, second)
	if got.err != nil || got.msg.GetApply().GetRevision() != 1 {
		t.Fatalf("second stream got %v, %v; want the unacked Apply", got.msg, got.err)
	}

	got = nextResult(t, first)
	if got.err == nil {
		t.Fatalf("older stream received %v after a newer one connected", got.msg)
	}
	if code := connect.CodeOf(got.err); code != connect.CodeAborted {
		t.Fatalf("older stream ended with %v, want aborted", got.err)
	}
}

func TestSyncStreamDeliversChangesFromNotifyAlone(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	notifier := pgnotify.New(f.pool.Config().ConnConfig, "placements", time.Hour)
	if err := notifier.Connect(ctx); err != nil {
		t.Fatalf("start notifier: %v", err)
	}
	go notifier.Run(ctx)
	client := serveSync(f, notifier, nil, testAgentConfig())

	stream := openSync(ctx, t, client, f.clusterID)
	if _, err := f.deploy(ctx, staticSpec); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	got := nextResult(t, stream)
	if got.err != nil || got.msg.GetApply().GetRevision() != 1 {
		t.Fatalf("got %v, %v; want an Apply at revision 1", got.msg, got.err)
	}
}

func TestSyncStreamDeliversChangesFromPollAlone(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	// Never started, so no notification reaches the stream.
	notifier := pgnotify.New(f.pool.Config().ConnConfig, "placements", 200*time.Millisecond)
	client := serveSync(f, notifier, nil, testAgentConfig())

	stream := openSync(ctx, t, client, f.clusterID)
	if _, err := f.deploy(ctx, staticSpec); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	got := nextResult(t, stream)
	if got.err != nil || got.msg.GetApply().GetRevision() != 1 {
		t.Fatalf("got %v, %v; want an Apply at revision 1", got.msg, got.err)
	}
}

func TestSyncStreamRejectsUnknownAgents(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := startSyncServer(t, f)
	ctx, info := connect.NewClientContext(t.Context())
	info.RequestHeader().Set("Authorization", "Bearer wrong")
	stream, err := client.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sendErr := stream.Send(&agentv1.SyncRequest{}); sendErr != nil {
		t.Logf("send: %v", sendErr)
	}
	_, err = stream.Receive()
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("err = %v, want unauthenticated", err)
	}
}

const (
	testApplyAttempts   = 2
	testApplyRetryDelay = 300
)

func testAgentConfig() AgentConfig {
	return AgentConfig{ServiceDefaults: testServiceDefaults(),
		CountLimits:          limits.Defaults(),
		AssertionMaxLifetime: 5 * testAssertionLifetime,
		JoinTokenTTL:         time.Hour,
		JoinTokenMaxTTL:      7 * 24 * time.Hour,
		ApplyAttempts:        testApplyAttempts,
		ApplyRetryDelay:      testApplyRetryDelay,

		WorkspaceNamespaceGrace: time.Hour,
	}
}

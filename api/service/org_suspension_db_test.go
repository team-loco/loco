package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	testSuspensionReason  = "unpaid invoice"
	otherSuspensionReason = "legal hold"
)

func (f *deployFixture) suspend(t *testing.T, reason string) (*adminv1.SuspendOrgResponse, error) {
	t.Helper()
	server := NewOrgServer(f.pool, f.queries, InvitationConfig{}, limits.Defaults(), nil)
	req := &adminv1.SuspendOrgRequest{OrgId: f.organizationID(t), Reason: reason}
	return server.SuspendOrg(systemAdminContext(t), req)
}

func (f *deployFixture) resume(t *testing.T) (*adminv1.ResumeOrgResponse, error) {
	t.Helper()
	server := NewOrgServer(f.pool, f.queries, InvitationConfig{}, limits.Defaults(), nil)
	return server.ResumeOrg(systemAdminContext(t), &adminv1.ResumeOrgRequest{OrgId: f.organizationID(t)})
}

func (f *deployFixture) mustSuspend(t *testing.T) *orgv1.Organization {
	t.Helper()
	resp, err := f.suspend(t, testSuspensionReason)
	if err != nil {
		t.Fatalf("suspend: %v", err)
	}
	return resp.GetOrganization()
}

func (f *deployFixture) mustResume(t *testing.T) *orgv1.Organization {
	t.Helper()
	resp, err := f.resume(t)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	return resp.GetOrganization()
}

func (f *deployFixture) orgEvents(t *testing.T, eventType string) []genDb.Event {
	t.Helper()
	rows, err := f.pool.Query(
		t.Context(),
		`SELECT data FROM audit_log WHERE action = $1 AND org_id = $2 AND target_type = $3 ORDER BY seq`,
		eventType,
		f.organizationID(t),
		events.SubjectOrg,
	)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	defer rows.Close()
	var found []genDb.Event
	for rows.Next() {
		var event genDb.Event
		if scanErr := rows.Scan(&event.Data); scanErr != nil {
			t.Fatalf("scan event: %v", scanErr)
		}
		found = append(found, event)
	}
	if rows.Err() != nil {
		t.Fatalf("list events: %v", rows.Err())
	}
	return found
}

func (f *deployFixture) pendingMessages(t *testing.T) []*agentv1.SyncResponse {
	t.Helper()
	var sent []*agentv1.SyncResponse
	session := newSyncSession(f.agentServer(), f.clusterID, skipKeptWorkspaces(func(msg *agentv1.SyncResponse) error {
		sent = append(sent, msg)
		return nil
	}))
	if err := session.sendPendingPlacements(t.Context()); err != nil {
		t.Fatalf("send pending placements: %v", err)
	}
	return sent
}

func (f *deployFixture) inventoryMessages(t *testing.T, entries ...*agentv1.InventoryEntry) []*agentv1.SyncResponse {
	t.Helper()
	var sent []*agentv1.SyncResponse
	session := newSyncSession(f.agentServer(), f.clusterID, skipKeptWorkspaces(func(msg *agentv1.SyncResponse) error {
		sent = append(sent, msg)
		return nil
	}))
	if err := session.reconcileInventory(t.Context(), &agentv1.Inventory{Entries: entries}); err != nil {
		t.Fatalf("reconcile inventory: %v", err)
	}
	return sent
}

func wantSuspendedError(t *testing.T, err error) {
	t.Helper()
	wantCode(t, err, connect.CodeFailedPrecondition)
	if !strings.Contains(err.Error(), ErrOrgSuspended.Error()) || !strings.Contains(err.Error(), testSuspensionReason) {
		t.Fatalf("error = %v, want the suspension and its reason", err)
	}
}

func TestSuspendAndResumeRequireSystemAdmin(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	orgID := f.organizationID(t)
	orgAdmin := secretAuthzContext(t, genDb.EntityScope{
		EntityType: genDb.EntityTypeOrganization,
		EntityID:   uuid.MustParse(orgID),
		Scope:      genDb.ScopeAdmin,
	})
	systemWriter := secretAuthzContext(
		t,
		genDb.EntityScope{EntityType: genDb.EntityTypeSystem, Scope: genDb.ScopeWrite},
	)
	server := NewOrgServer(f.pool, f.queries, InvitationConfig{}, limits.Defaults(), nil)

	for name, ctx := range map[string]context.Context{"org admin": orgAdmin, "system writer": systemWriter} {
		_, err := server.SuspendOrg(ctx, &adminv1.SuspendOrgRequest{OrgId: orgID, Reason: testSuspensionReason})
		if codeOf(err) != connect.CodePermissionDenied {
			t.Fatalf("%s suspended the organization: %v", name, err)
		}
		_, err = server.ResumeOrg(ctx, &adminv1.ResumeOrgRequest{OrgId: orgID})
		if codeOf(err) != connect.CodePermissionDenied {
			t.Fatalf("%s resumed the organization: %v", name, err)
		}
	}
	org, err := f.queries.GetOrgByID(t.Context(), uuid.MustParse(orgID))
	if err != nil {
		t.Fatal(err)
	}
	if org.SuspendedAt != nil {
		t.Fatal("a denied request suspended the organization")
	}
}

func TestSuspendOrgOfAnUnknownOrganizationIsNotFound(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	server := NewOrgServer(f.pool, f.queries, InvitationConfig{}, limits.Defaults(), nil)
	req := &adminv1.SuspendOrgRequest{OrgId: uuid.NewString(), Reason: testSuspensionReason}
	_, err := server.SuspendOrg(systemAdminContext(t), req)
	wantCode(t, err, connect.CodeNotFound)
}

func TestSuspendAndResumeAreIdempotent(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatalf("deploy: %v", err)
	}

	first := f.mustSuspend(t)
	if first.GetSuspendedAt() == nil || first.GetSuspensionReason() != testSuspensionReason {
		t.Fatalf("suspended org = %v, want suspended for %q", first, testSuspensionReason)
	}
	again, err := f.suspend(t, otherSuspensionReason)
	if err != nil {
		t.Fatalf("suspend again: %v", err)
	}
	repeated := again.GetOrganization()
	if repeated.GetSuspensionReason() != testSuspensionReason ||
		!repeated.GetSuspendedAt().AsTime().Equal(first.GetSuspendedAt().AsTime()) {
		t.Fatalf("a repeated suspension changed the org to %v", repeated)
	}
	if got := f.placement(t, f.clusterID).DesiredRevision; got != 2 {
		t.Fatalf("desired revision after two suspensions = %d, want 2", got)
	}
	suspended := f.orgEvents(t, audit.OrgSuspended)
	if len(suspended) != 1 {
		t.Fatalf("%d org.suspended events, want 1", len(suspended))
	}
	var data map[string]string
	if err := json.Unmarshal(suspended[0].Data, &data); err != nil || data[events.FieldReason] != testSuspensionReason {
		t.Fatalf("org.suspended data = %s (%v), want the reason", suspended[0].Data, err)
	}

	resumed := f.mustResume(t)
	if resumed.GetSuspendedAt() != nil || resumed.GetSuspensionReason() != "" {
		t.Fatalf("resumed org = %v, want no suspension", resumed)
	}
	f.mustResume(t)
	if got := f.placement(t, f.clusterID).DesiredRevision; got != 3 {
		t.Fatalf("desired revision after two resumes = %d, want 3", got)
	}
	if n := len(f.orgEvents(t, audit.OrgResumed)); n != 1 {
		t.Fatalf("%d org.resumed events, want 1", n)
	}
}

func TestSuspensionStopsThePlacementAndResumeRestoresIt(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	server := f.agentServer()
	deploymentID, err := f.deploy(ctx, staticSpec)
	if err != nil {
		t.Fatalf("deploy: %v", err)
	}
	running := f.placement(t, f.clusterID)
	server.recordApplied(ctx, f.clusterID, applied(running.ID, 1))
	server.recordStatus(ctx, f.clusterID, 0, &agentv1.PlacementStatus{
		PlacementId:      running.ID.String(),
		ObservedRevision: 1,
		Available:        true,
		Healthy:          true,
		Deployed:         true,
		ReadyReplicas:    1,
	})
	if status := f.deploymentStatus(t, deploymentID); status != genDb.DeploymentStatusRunning {
		t.Fatalf("deployment status = %s, want running", status)
	}

	f.mustSuspend(t)
	stopped := f.placement(t, f.clusterID)
	if stopped.DesiredDeleted || !bytes.Equal(stopped.DesiredSpec, running.DesiredSpec) ||
		stopped.DesiredRevision != 2 {
		t.Fatalf("suspended placement = deleted %v spec %q rev %d, want the spec kept at rev 2",
			stopped.DesiredDeleted, stopped.DesiredSpec, stopped.DesiredRevision)
	}
	if stopped.ReadyReplicas != 0 {
		t.Fatalf("suspended placement reports %d replicas", stopped.ReadyReplicas)
	}
	sent := f.pendingMessages(t)
	if len(sent) != 1 || sent[0].GetDelete().GetPlacementId() != running.ID.String() ||
		sent[0].GetDelete().GetRevision() != 2 {
		t.Fatalf("sent %v, want a Delete of the placement at revision 2", sent)
	}

	server.recordApplied(ctx, f.clusterID, applied(running.ID, 2))
	if got := f.placement(t, f.clusterID); got.AppliedRevision != 2 {
		t.Fatalf("applied revision after the stop was acked = %d, want 2", got.AppliedRevision)
	}
	server.recordStatus(ctx, f.clusterID, 0, &agentv1.PlacementStatus{
		PlacementId:      running.ID.String(),
		ObservedRevision: 1,
		Available:        true,
		Healthy:          true,
		Deployed:         true,
		ReadyReplicas:    1,
	})
	if got := f.placement(t, f.clusterID); got.ReadyReplicas != 0 {
		t.Fatal("a late status report marked the suspended placement ready")
	}
	if status := f.deploymentStatus(t, deploymentID); status != genDb.DeploymentStatusRunning {
		t.Fatalf("deployment status while suspended = %s, want running", status)
	}
	if acked := f.pendingMessages(t); len(acked) != 0 {
		t.Fatalf("sent %v after the stop was acked", acked)
	}
	leftover := &agentv1.InventoryEntry{PlacementId: running.ID.String(), Revision: 1}
	if present := f.inventoryMessages(t, leftover); len(present) != 1 || present[0].GetDelete() == nil {
		t.Fatalf("sent %v for an application still on the cluster, want a Delete", present)
	}
	if absent := f.inventoryMessages(t); len(absent) != 0 {
		t.Fatalf("sent %v for a stopped application", absent)
	}

	f.mustResume(t)
	sent = f.pendingMessages(t)
	if len(sent) != 1 || sent[0].GetApply().GetRevision() != 3 ||
		!bytes.Equal(sent[0].GetApply().GetApplication(), running.DesiredSpec) {
		t.Fatalf("sent %v, want an Apply of the original spec at revision 3", sent)
	}
	if n := f.count(t, `SELECT count(*) FROM deployments WHERE resource_id = $1`); n != 1 {
		t.Fatalf("%d deployments after suspend and resume, want 1", n)
	}
}

func TestDeploymentsAreRejectedWhileSuspended(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := createTestDeployment(t, f, sameRegionSpec); err != nil {
		t.Fatalf("create deployment: %v", err)
	}
	f.finishRollouts(t)
	f.mustSuspend(t)

	_, err := createTestDeployment(t, f, sameRegionSpec)
	wantSuspendedError(t, err)
	wantSuspendedError(t, scaleResource(t, f, 2))
	wantSuspendedError(t, restartResource(t, f, f.envID, "", genDb.ScopeWrite))
	_, err = f.deploy(t.Context(), staticSpec)
	wantSuspendedError(t, err)
	if n := f.count(t, `SELECT count(*) FROM deployments WHERE resource_id = $1`); n != 1 {
		t.Fatalf("%d deployments after rejected deploys, want 1", n)
	}

	f.mustResume(t)
	f.finishRollouts(t)
	if err := scaleResource(t, f, 2); err != nil {
		t.Fatalf("scale after resume: %v", err)
	}
}

func TestApplyIsRejectedWhileSuspended(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	f.mustSuspend(t)

	_, err := applyFile(t, f, planFileHeader+applyFileWorker, applyOptions{}, f.applyScopes(t))
	wantSuspendedError(t, err)
	if f.hasResource(t, "worker") {
		t.Fatal("a rejected apply created the service")
	}
}

func TestDeployCommittedWhileSuspendWaitsIsStopped(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if rollbackErr := tx.Rollback(
			context.Background(),
		); rollbackErr != nil &&
			!errors.Is(rollbackErr, pgx.ErrTxClosed) {
			t.Errorf("rollback: %v", rollbackErr)
		}
	}()
	qtx := genDb.New(tx)
	if err := lockOrganization(ctx, qtx, f.workspaceID(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := recordTestDeployment(
		ctx,
		qtx,
		limits.Install(limits.Defaults()),
		f.paramsFor(f.clusterID),
		staticSpec,
	); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, suspendErr := f.suspend(t, testSuspensionReason)
		done <- suspendErr
	}()
	dbtest.WaitForLockWaiters(t, f.pool, 1)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("suspend: %v", err)
	}

	if got := f.placement(t, f.clusterID).DesiredRevision; got != 2 {
		t.Fatalf("desired revision = %d, want the deploy's placement stopped at 2", got)
	}
	sent := f.pendingMessages(t)
	if len(sent) != 1 || sent[0].GetDelete() == nil {
		t.Fatalf("sent %v, want the racing deploy's placement sent as a Delete", sent)
	}
}

func TestSuspensionCancelsBuildsAndRefusesNewOnes(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	queued := f.insertBuild(t, genDb.BuildStatusQueued)
	running := f.insertBuild(t, genDb.BuildStatusRunning)
	succeeded := f.insertBuild(t, genDb.BuildStatusSucceeded)
	awaiting := f.insertBuild(t, genDb.BuildStatusAwaitingUpload)

	f.mustSuspend(t)
	for _, id := range []string{queued, running, awaiting} {
		build := f.row(t, id)
		if build.Status != genDb.BuildStatusCanceled || build.Message != suspendedBuildMessage {
			t.Fatalf("build %s = %s %q, want canceled by the suspension", id, build.Status, build.Message)
		}
	}
	if build := f.row(t, succeeded); build.Status != genDb.BuildStatusSucceeded {
		t.Fatalf("finished build = %s, want it kept", build.Status)
	}

	fresh := f.insertBuild(t, genDb.BuildStatusAwaitingUpload)
	resourceID := f.row(t, fresh).ResourceID
	_, _, err := f.server.queueBuild(f.ctx, f.pool, uuid.MustParse(fresh), resourceID)
	wantSuspendedError(t, err)
}

// pendingFor is what the API sends the bucket's cluster when it reports the bucket at revision.
func (b *bucketFixture) pendingFor(t *testing.T, placement genDb.Placement, revision int64) []*agentv1.SyncResponse {
	t.Helper()
	var sent []*agentv1.SyncResponse
	session := newSyncSession(b.agent, placement.ClusterID, skipKeptWorkspaces(func(msg *agentv1.SyncResponse) error {
		sent = append(sent, msg)
		return nil
	}))
	entry := &agentv1.InventoryEntry{PlacementId: placement.ID.String(), Revision: revision}
	if err := session.reconcileInventory(
		t.Context(), &agentv1.Inventory{Entries: []*agentv1.InventoryEntry{entry}},
	); err != nil {
		t.Fatalf("reconcile inventory: %v", err)
	}
	return sent
}

func TestSuspensionKeepsTheBucketOnItsCluster(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	stored := b.bucketPlacement(t)
	if rules := b.placedBucket(t, b.bucketID).ExpiryRules; len(rules) == 0 {
		t.Fatal("the bucket has no expiry rules to pause")
	}

	b.mustSuspend(t)
	sent := b.pendingFor(t, stored, stored.DesiredRevision)
	if len(sent) != 1 || sent[0].GetApply() == nil {
		t.Fatalf("sent %v to a suspended organization's cluster, want the bucket applied", sent)
	}
	var delivered locoControllerV1.PlacementPayload
	if err := json.Unmarshal(sent[0].GetApply().GetApplication(), &delivered); err != nil {
		t.Fatal(err)
	}
	if bucket := delivered.AppSpec.BucketSpec; !bucket.WritesPaused || len(bucket.ExpiryRules) != 0 {
		t.Errorf("delivered %+v, want writes paused and no expiry rules", bucket)
	}
	suspended := b.bucketPlacement(t)
	b.agent.recordApplied(t.Context(), stored.ClusterID, applied(stored.ID, suspended.DesiredRevision))
	if sent = b.pendingFor(t, stored, suspended.DesiredRevision); len(sent) != 0 {
		t.Fatalf("sent %v to a cluster that holds the suspended bucket, want nothing", sent)
	}

	b.mustResume(t)
	sent = b.pendingFor(t, stored, suspended.DesiredRevision)
	if len(sent) != 1 || !bytes.Equal(sent[0].GetApply().GetApplication(), stored.DesiredSpec) {
		t.Fatalf("sent %v after the resume, want an Apply of the original spec", sent)
	}
}

func TestDeletingASuspendedOrganizationsBucketDeletesItsData(t *testing.T) {
	t.Parallel()
	b := newBucketFixture(t)
	b.mustSuspend(t)
	placement := b.bucketPlacement(t)
	if _, err := b.resources.DeleteResource(
		b.as(t, genDb.ScopeAdmin), &resourcev1.DeleteResourceRequest{ResourceId: b.bucketID.String()},
	); err != nil {
		t.Fatal(err)
	}
	sent := b.pendingFor(t, placement, placement.DesiredRevision)
	if len(sent) != 1 || sent[0].GetDelete() == nil {
		t.Fatalf("sent %v after the delete, want a Delete", sent)
	}
}

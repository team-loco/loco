package service

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var testFingerprint = []byte{1, 2, 3, 4, 5, 6, 7, 8}

// servingStatus is a status with testFingerprint of a placement that runs its desired revision.
func servingStatus(placement genDb.Placement) *agentv1.PlacementStatus {
	return &agentv1.PlacementStatus{
		PlacementId: placement.ID.String(), DeploymentId: placement.DeploymentID.String(),
		ObservedRevision: placement.DesiredRevision, ReadyReplicas: 1, DesiredReplicas: 1,
		Available: true, Healthy: true, Deployed: true, Fingerprint: testFingerprint,
	}
}

func statusInventory(placement genDb.Placement, fingerprint []byte) *agentv1.Inventory {
	return &agentv1.Inventory{Complete: true, Entries: []*agentv1.InventoryEntry{{
		PlacementId: placement.ID.String(), Revision: placement.DesiredRevision, StatusFingerprint: fingerprint,
	}}}
}

// wantAsked checks whether an inventory in which the placement has the fingerprint makes the API ask for its status.
func wantAsked(t *testing.T, f *deployFixture, placement genDb.Placement, fingerprint []byte, want bool) {
	t.Helper()
	session, _ := recordingSession(f)
	result, err := session.recordPlacementInventory(t.Context(), statusInventory(placement, fingerprint))
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Equal(result.unsavedStatuses, []string{placement.ID.String()}); got != want ||
		len(result.unsavedStatuses) > 1 {
		t.Errorf("asked for the statuses %v, want the placement's: %t", result.unsavedStatuses, want)
	}
}

func servingPlacement(t *testing.T) (*deployFixture, genDb.Placement) {
	t.Helper()
	f := newDeployFixture(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatal(err)
	}
	placement := f.placement(t, f.clusterID)
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, servingStatus(placement))
	wantAsked(t, f, placement, testFingerprint, false)
	return f, placement
}

func TestAnInventoryAsksForStatusesThatAreNotSaved(t *testing.T) {
	t.Parallel()
	f, placement := servingPlacement(t)
	wantAsked(t, f, placement, nil, false)
	session, sent := recordingSession(f)
	if err := session.handleNow(t.Context(), inventoryChunk(statusInventory(placement, []byte{9}))); err != nil {
		t.Fatal(err)
	}
	if len(*sent) == 0 {
		t.Fatal("sent nothing, want a request for the placement's status")
	}
	asked := (*sent)[0].GetSendStatuses().GetPlacementIds()
	if len(*sent) != 1 || !slices.Equal(asked, []string{placement.ID.String()}) {
		t.Errorf("sent %v, want a request for the placement's status", *sent)
	}

	// The newest status has no fingerprint, so the one of the status before it no longer counts.
	unmarked := servingStatus(placement)
	unmarked.Fingerprint = nil
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, unmarked)
	wantAsked(t, f, placement, testFingerprint, true)
}

func TestAStatusTheAPIDoesNotSaveIsAskedForAgain(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*agentv1.PlacementStatus){
		"an unknown replica state": func(s *agentv1.PlacementStatus) {
			s.Replicas = []*deploymentv1.Replica{{Uid: "uid", Name: planSvc, State: "Unheard of"}}
		},
		"a revision from the future": func(s *agentv1.PlacementStatus) { s.ObservedRevision++ },
		"a deployment the placement never had": func(s *agentv1.PlacementStatus) {
			s.DeploymentId = uuid.NewString()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, placement := servingPlacement(t)
			status := servingStatus(placement)
			status.Fingerprint = []byte{9}
			change(status)
			f.agentServer().recordStatus(t.Context(), f.clusterID, 0, status)
			wantAsked(t, f, placement, []byte{9}, true)
			wantAsked(t, f, placement, testFingerprint, false)
		})
	}
}

func TestANewRevisionAsksForTheSameStatusAgain(t *testing.T) {
	t.Parallel()
	f, _ := servingPlacement(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatal(err)
	}
	wantAsked(t, f, f.placement(t, f.clusterID), testFingerprint, true)
}

func TestNoStatusIsAskedForThatTheAPIWouldIgnore(t *testing.T) {
	t.Parallel()
	t.Run("suspended", func(t *testing.T) {
		t.Parallel()
		f, _ := servingPlacement(t)
		f.mustSuspend(t)
		wantAsked(t, f, f.placement(t, f.clusterID), testFingerprint, false)
	})
	t.Run("deleted", func(t *testing.T) {
		t.Parallel()
		f, _ := servingPlacement(t)
		if err := withTx(t.Context(), f.pool, func(qtx *genDb.Queries) error {
			return removePlacement(t.Context(), qtx, f.resourceID, f.envID, f.clusterID)
		}); err != nil {
			t.Fatal(err)
		}
		wantAsked(t, f, f.placement(t, f.clusterID), testFingerprint, false)
	})
}

func TestAFailedApplyAsksForTheStatusThatBringsTheRegionBack(t *testing.T) {
	t.Parallel()
	f, placement := servingPlacement(t)
	server := f.agentServer()
	failure := applied(placement.ID, placement.DesiredRevision)
	failure.Error = testApplyFailure
	for range server.config.ApplyAttempts {
		server.recordApplied(t.Context(), f.clusterID, failure)
	}
	if got := f.placement(t, f.clusterID).Status; got != genDb.PlacementStatusFailed {
		t.Fatalf("placement is %s after every apply failed, want failed", got)
	}
	wantAsked(t, f, placement, testFingerprint, true)
	server.recordStatus(t.Context(), f.clusterID, 0, servingStatus(placement))
	if got := f.placement(t, f.clusterID).Status; got != genDb.PlacementStatusRunning {
		t.Errorf("placement is %s after its healthy status was sent again, want running", got)
	}
	wantAsked(t, f, placement, testFingerprint, false)
}

func TestARegionThatWasUnknownIsAskedForItsStatus(t *testing.T) {
	t.Parallel()
	f := newResourceStatusFixture(t)
	f.deployProduction(t, 1)
	placement := f.placement(t, f.clusterID)
	server := f.agentServer()
	server.recordStatus(t.Context(), f.clusterID, 0, servingStatus(placement))
	wantAsked(t, f.deployFixture, placement, testFingerprint, false)

	// Any change to the resource stamps every region's status, a silent cluster's too.
	f.heartbeat(t, f.clusterID, time.Now().Add(-statusClusterSilent), clusterHealthHealthy)
	if err := recordRegionStatusesNow(t, f); err != nil {
		t.Fatal(err)
	}
	back := time.Now()
	f.heartbeat(t, f.clusterID, back, clusterHealthHealthy)
	wantAsked(t, f.deployFixture, placement, testFingerprint, true)
	server.recordStatus(t.Context(), f.clusterID, 0, servingStatus(placement))
	region := f.region(t, f.envID, testRegion)
	if region.GetStatus() != resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY ||
		region.GetStatusSince().AsTime().Before(back.Add(-time.Minute)) {
		t.Errorf("region is %s since %v, want healthy since it came back at %v",
			region.GetStatus(), region.GetStatusSince().AsTime(), back)
	}
	wantAsked(t, f.deployFixture, placement, testFingerprint, false)
}

func recordRegionStatusesNow(t *testing.T, f *resourceStatusFixture) error {
	t.Helper()
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		return err
	}
	if err = recordRegionStatuses(t.Context(), tx, f.resourceID, f.silentAfter); err != nil {
		return err
	}
	return tx.Commit(t.Context())
}

func TestARestoredVolumeIsAskedForTheProblemItsDeletionHid(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	if _, err := f.deleteVolume(t, testVolumeSlug, false); err != nil {
		t.Fatal(err)
	}
	placement := f.volumePlacement(t)
	status := servingStatus(placement)
	status.Problem = &agentv1.ProblemReport{Reason: string(loco.ProblemRestarting)}
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, status)
	wantAsked(t, f.deployFixture, placement, testFingerprint, false)
	if err := f.restoreVolume(t); err != nil {
		t.Fatal(err)
	}
	wantAsked(t, f.deployFixture, f.volumePlacement(t), testFingerprint, true)
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, status)
	if got := f.volumePlacement(t).ProblemReason; got != status.GetProblem().GetReason() {
		t.Errorf("the restored volume's problem is %q, want %q", got, status.GetProblem().GetReason())
	}
}

func TestAVolumeWhoseSizeCouldNotBeStoredIsAskedForItAgain(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.exec(t, "ALTER TABLE resource_environments ADD CONSTRAINT refuse CHECK ((spec->>'sizeGib')::int < 20) NOT VALID")
	placement := f.volumePlacement(t)
	status := servingStatus(placement)
	status.VolumeSizeGib = new(int32(20))
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, status)
	wantAsked(t, f.deployFixture, placement, testFingerprint, true)
}

func TestStatusesAreAskedForInChunks(t *testing.T) {
	t.Parallel()
	var chunks []int
	session := &syncSession{sendFn: func(msg *agentv1.SyncResponse) error {
		chunks = append(chunks, len(msg.GetSendStatuses().GetPlacementIds()))
		return nil
	}}
	if err := session.askStatuses(make([]string, statusChunkEntries+1)); err != nil {
		t.Fatal(err)
	}
	if len(chunks) != 2 || chunks[0] != statusChunkEntries || chunks[1] != 1 {
		t.Errorf("asked in chunks of %v, want %d and 1", chunks, statusChunkEntries)
	}
}

func TestAQuietRegionWasLastReportedAtItsClustersLastHeartbeat(t *testing.T) {
	t.Parallel()
	f := newResourceStatusFixture(t)
	f.deployProduction(t, 1)
	if got := f.region(t, f.envID, testRegion).GetReportedAt(); got != nil {
		t.Errorf("a region without a status was reported at %v", got.AsTime())
	}
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, servingStatus(f.placement(t, f.clusterID)))
	if _, err := f.pool.Exec(t.Context(),
		`UPDATE placements SET status_updated_at = NOW() - interval '3 days'`); err != nil {
		t.Fatal(err)
	}
	beat := time.Now().Add(-statusClusterSilent).UTC().Truncate(time.Millisecond)
	f.heartbeat(t, f.clusterID, beat, clusterHealthHealthy)
	region := f.region(t, f.envID, testRegion)
	if got := region.GetStatus(); got != resourcev1.ResourceStatus_RESOURCE_STATUS_UNKNOWN {
		t.Errorf("region is %s, want unknown", got)
	}
	if got := region.GetReportedAt().AsTime(); !got.Equal(beat) {
		t.Errorf("region was last reported at %v, want its cluster's last heartbeat at %v", got, beat)
	}
}

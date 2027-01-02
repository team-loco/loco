package service

import (
	"context"
	"strconv"
	"testing"

	"connectrpc.com/connect/v2"

	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

// reportSize records that the cluster saw the placement and the volume's disk has or grows to sizeGiB.
func (f *volumeFixture) reportSize(t *testing.T, placement genDb.Placement, sizeGiB int32) {
	t.Helper()
	f.reportDiskOf(t, placement, &agentv1.PlacementStatus{
		Available: true, Healthy: true, Deployed: true, ReadyReplicas: 1, VolumeSizeGib: &sizeGiB,
	})
}

// wantSize checks the volume's stored and placed size and the lowest one it can have.
func (f *volumeFixture) wantSize(t *testing.T, size, minimum int32) {
	t.Helper()
	environment := f.environment(t)
	placed := f.placedSize(t, f.clusterID)
	if got := environment.GetSpec().GetVolume().GetSizeGib(); got != size || placed != strconv.Itoa(int(size))+"Gi" {
		t.Errorf("volume has %d GiB and is placed with %s, want %d GiB", got, placed, size)
	}
	if got := environment.GetVolume().GetMinSizeGib(); got != minimum {
		t.Errorf("volume can go down to %d GiB, want %d", got, minimum)
	}
}

func (f *volumeFixture) resize(t *testing.T, sizeGiB int32) {
	t.Helper()
	if err := f.grow(t, sizeGiB, f.environment(t).GetRevision()); err != nil {
		t.Fatalf("resize to %d GiB: %v", sizeGiB, err)
	}
}

func (f *volumeFixture) limitStorage(t *testing.T, sizeGiB int32) {
	t.Helper()
	f.exec(t, `INSERT INTO org_limit_overrides (org_id, volume_storage_gib, reason)
SELECT org_id, $2, 'test' FROM workspaces WHERE id = $1`, f.workspaceID(t), sizeGiB)
}

func TestAVolumeTakesBackASizeItsDiskDoesNotHave(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.limitStorage(t, 24)
	f.wantSize(t, testVolumeSize, testVolumeSize)
	f.reportSize(t, f.volumePlacement(t), testVolumeSize)
	f.resize(t, 20)
	f.wantSize(t, 20, testVolumeSize)
	_, err := f.createVolume(t, "other", 5, f.envID)
	wantCode(t, err, connect.CodeResourceExhausted)

	wantDetail(t, f.grow(t, testVolumeSize-1, f.environment(t).GetRevision()),
		connect.CodeInvalidArgument, testVolumeSlug, "10 GiB")
	f.resize(t, testVolumeSize)
	f.wantSize(t, testVolumeSize, testVolumeSize)
	if _, err = f.createVolume(t, "other", 5, f.envID); err != nil {
		t.Errorf("create a volume in the space taken back: %v", err)
	}
}

func TestAVolumeKeepsItsSizeWhenItsClusterStopsReportingOne(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.reportSize(t, f.volumePlacement(t), testVolumeSize)
	f.resize(t, 20)
	f.reportDisk(t, &agentv1.PlacementStatus{Available: true})
	f.wantSize(t, 20, 20)
	wantCode(t, f.grow(t, testVolumeSize, f.environment(t).GetRevision()), connect.CodeInvalidArgument)
}

// The cluster grows the disk before it sees that the size was taken back.
func TestAVolumeGetsTheSizeItsDiskGrewTo(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.reportSize(t, f.volumePlacement(t), testVolumeSize)
	f.resize(t, 20)
	grown := f.volumePlacement(t)
	f.resize(t, testVolumeSize)
	f.limitStorage(t, 15)
	revision, environmentRevision := f.environment(t).GetRevision(), f.environmentRevision(t)

	f.reportSize(t, grown, 20)
	f.wantSize(t, 20, 20)
	if f.environment(t).GetRevision() == revision || f.environmentRevision(t) == environmentRevision {
		t.Error("a change made for the smaller size still applies")
	}
	wantCode(t, f.grow(t, 15, f.environment(t).GetRevision()), connect.CodeInvalidArgument)
	wantCode(t, f.grow(t, 21, f.environment(t).GetRevision()), connect.CodeResourceExhausted)

	raised := f.volumePlacement(t)
	f.reportSize(t, raised, 20)
	f.reportSize(t, raised, testVolumeSize)
	f.reportSize(t, grown, testVolumeSize)
	f.wantSize(t, 20, 20)
	if now := f.volumePlacement(t).DesiredRevision; now != raised.DesiredRevision {
		t.Errorf("repeated and late reports placed the volume again: revision %d, want %d", now, raised.DesiredRevision)
	}
	var recorded int
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM audit_log WHERE action = 'resource.updated'
AND principal_type = 'system' AND resource_id = $1 AND changes->'sizeGib' = '{"before": 10, "after": 20}'`,
		f.volumeID).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != 1 {
		t.Errorf("%d audit records of the raised size, want 1", recorded)
	}
}

// The report holds the volume while the smaller size is saved.
func TestASizeIsNotTakenBackWhileItsDiskGrows(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.reportSize(t, f.volumePlacement(t), testVolumeSize)
	f.resize(t, 20)
	grown, revision := f.volumePlacement(t), f.environment(t).GetRevision()
	report, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer report.Rollback(context.WithoutCancel(t.Context()))
	qtx := genDb.New(report)
	if _, err = qtx.LockPlacementResource(t.Context(), genDb.LockPlacementResourceParams{
		ID: grown.ID, ClusterID: f.clusterID,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = qtx.UpdatePlacementStatus(t.Context(), genDb.UpdatePlacementStatusParams{
		ID: grown.ID, ClusterID: f.clusterID, ObservedRevision: grown.DesiredRevision, VolumeSizeGib: new(int32(20)),
	}); err != nil {
		t.Fatal(err)
	}
	saved := make(chan error, 1)
	go func() { saved <- f.grow(t, testVolumeSize, revision) }()
	waitForBlocked(t, f.pool, "LockResources")
	if err = report.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantDetail(t, <-saved, connect.CodeInvalidArgument, "20 GiB")
	f.wantSize(t, 20, 20)
}

func TestAVolumeWithoutADiskTakesAnySize(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.reportSize(t, f.volumePlacement(t), 0)
	f.resize(t, 500)
	f.wantSize(t, 500, 1)
	f.resize(t, 2)
	f.wantSize(t, 2, 1)
	f.reportSize(t, f.volumePlacement(t), 2)
	wantCode(t, f.grow(t, 1, f.environment(t).GetRevision()), connect.CodeInvalidArgument)
}

func TestASizeThatCannotBeStoredKeepsTheReport(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.exec(t, "ALTER TABLE resource_environments ADD CONSTRAINT refuse CHECK ((spec->>'sizeGib')::int < 20) NOT VALID")
	report := func() {
		placement := f.volumePlacement(t)
		if err := f.agentServer().saveStatus(t.Context(), f.clusterID, 0, &agentv1.PlacementStatus{
			PlacementId: placement.ID.String(), DeploymentId: placement.DeploymentID.String(),
			ObservedRevision: placement.DesiredRevision, VolumeSizeGib: new(int32(20)),
		}); err != nil {
			t.Fatalf("one volume's size ends the cluster's reports: %v", err)
		}
	}
	report()
	f.wantSize(t, testVolumeSize, 20)
	f.exec(t, "ALTER TABLE resource_environments DROP CONSTRAINT refuse")
	report()
	f.wantSize(t, 20, 20)
}

func TestAVolumeStaysAsLargeAsItsSourceDuringARestore(t *testing.T) {
	t.Parallel()
	f := newBackedUpVolume(t)
	id, err := f.restore(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.volumeID = id
	f.wantSize(t, testVolumeSize, testVolumeSize)
	wantDetail(t, f.grow(t, testVolumeSize-1, f.environment(t).GetRevision()),
		connect.CodeInvalidArgument, "restored", "10 GiB")
	f.resize(t, 20)
	f.reportDisk(t, &agentv1.PlacementStatus{})
	f.wantSize(t, 20, 20)

	f.reportDisk(t, &agentv1.PlacementStatus{
		VolumeBackups: &deploymentv1.VolumeBackups{}, VolumeSizeGib: new(int32(testVolumeSize)),
	})
	f.wantSize(t, 20, testVolumeSize)
}

func TestAVolumeStaysWithinTheLargestSizeOfItsOrganization(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	limit := func(sizeGiB int32) {
		f.exec(t, `INSERT INTO org_limit_overrides (org_id, max_volume_size_gib, reason)
SELECT org_id, $2, 'test' FROM workspaces WHERE id = $1
ON CONFLICT (org_id) DO UPDATE SET max_volume_size_gib = EXCLUDED.max_volume_size_gib`, f.workspaceID(t), sizeGiB)
	}
	limit(20)
	_, err := f.createVolume(t, "large", 21, f.envID)
	wantDetail(t, err, connect.CodeResourceExhausted, "at most 20 GiB", "LOCO_LIMIT_MAX_VOLUME_SIZE_GIB")
	if _, err = f.createVolume(t, "fits", 20, f.envID); err != nil {
		t.Errorf("create a volume of the largest size: %v", err)
	}
	wantDetail(t, f.grow(t, 21, f.environment(t).GetRevision()), connect.CodeResourceExhausted, "at most 20 GiB")
	f.reportSize(t, f.volumePlacement(t), testVolumeSize)
	f.wantSize(t, testVolumeSize, testVolumeSize)
	f.resize(t, 20)

	limit(5)
	f.resize(t, 15)
	wantCode(t, f.grow(t, 16, f.environment(t).GetRevision()), connect.CodeResourceExhausted)
}

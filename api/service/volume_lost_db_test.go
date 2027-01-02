package service

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// sentVolume is the volume as its cluster gets it.
func (f *volumeFixture) sentVolume(t *testing.T) *locoControllerV1.VolumeSpec {
	t.Helper()
	sent, err := listSyncPlacements(t.Context(), f.queries, f.clusterID, []uuid.UUID{f.volumePlacement(t).ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatalf("the cluster gets %d placements, want the volume's", len(sent))
	}
	var payload locoControllerV1.PlacementPayload
	if err = json.Unmarshal(sent[0].DesiredSpec, &payload); err != nil {
		t.Fatal(err)
	}
	return payload.AppSpec.VolumeSpec
}

// sentHadDisk is whether the volume's cluster is told that the volume had a disk.
func (f *volumeFixture) sentHadDisk(t *testing.T) bool {
	t.Helper()
	return f.sentVolume(t).HadDisk
}

func TestAClusterIsToldThatAVolumeHadADisk(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.reportSize(t, f.volumePlacement(t), 0)
	if f.sentHadDisk(t) {
		t.Fatal("a volume whose disk was never made had one")
	}
	before := f.volumePlacement(t)
	f.reportSize(t, before, testVolumeSize)
	if f.volumePlacement(t).DesiredRevision != before.DesiredRevision {
		t.Error("the report of a disk places the volume again")
	}
	// A rebuilt cluster reports no size, or that there is no disk.
	f.reportDisk(t, &agentv1.PlacementStatus{})
	f.reportSize(t, f.volumePlacement(t), 0)
	if !f.sentHadDisk(t) {
		t.Error("the cluster would make an empty disk for a volume that had one")
	}
	f.resize(t, 20)
	if !f.sentHadDisk(t) {
		t.Error("a new size forgets that the volume had a disk")
	}
}

// A cluster still deletes the old disk when loco.yaml creates the volume again in the same environment.
func TestAVolumeAppliedAgainStartsWithoutADiskOrBackups(t *testing.T) {
	t.Parallel()
	f := newVolumeApplyFixture(t)
	file := volumeFile(testVolumeSize, volumeService(fileDatabase, ""))
	f.apply(t, file)
	// The volume stays in another environment, which keeps its ID.
	if _, err := f.tryApply(t, file, f.prepareStaging(t)); err != nil {
		t.Fatal(err)
	}
	f.resize(t, 20)
	old := f.volumePlacement(t)
	f.reportSize(t, old, 20)
	f.exec(t, "UPDATE placements SET backup_failing_since = now(), last_daily_backup_at = now() - interval '9 days'")
	f.apply(t, volumeFile(0, volumeService(fileDatabase, "")))
	f.sweepDue(t)
	if f.disks(t) != 1 {
		t.Fatal("the volume is not deleted in one environment alone")
	}
	f.apply(t, file)

	created := f.volumePlacement(t)
	if created.ID != old.ID || created.VolumeSizeGib != nil {
		t.Fatalf("placement = %s with %v GiB, want %s without a size", created.ID, created.VolumeSizeGib, old.ID)
	}
	if created.BackupFailingSince != nil || created.LastDailyBackupAt != nil {
		t.Errorf("the new volume has the old one's backups: failing since %v, last %v",
			created.BackupFailingSince, created.LastDailyBackupAt)
	}
	f.reportSize(t, old, 20)
	f.wantSize(t, testVolumeSize, testVolumeSize)
	if f.sentHadDisk(t) {
		t.Fatal("the deleted disk counts as the new volume's")
	}
	f.reportSize(t, f.volumePlacement(t), testVolumeSize)
	if !f.sentHadDisk(t) {
		t.Error("the new volume's disk does not count")
	}
}

func TestADiskCountsWhateverRevisionReportsIt(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	first := f.volumePlacement(t)
	f.resize(t, 20)
	f.reportSize(t, first, testVolumeSize)
	if !f.sentHadDisk(t) {
		t.Error("a disk reported for the revision before a new size does not count")
	}
}

func TestASuspendedVolumeIsSentAsOneThatHadADisk(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.reportSize(t, f.volumePlacement(t), testVolumeSize)
	f.mustSuspend(t)
	if !f.sentHadDisk(t) {
		t.Error("the suspended volume's cluster would make an empty disk")
	}
}

func TestABackupReportAloneDoesNotCountAsADisk(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.reportDisk(t, &agentv1.PlacementStatus{
		VolumeBackups: &deploymentv1.VolumeBackups{}, VolumeSizeGib: new(int32(0)),
	})
	if f.sentHadDisk(t) {
		t.Error("the cluster would make no disk for a volume that never had one")
	}
}

func TestABackupOfALostVolumeIsRestored(t *testing.T) {
	t.Parallel()
	f := newBackedUpVolume(t)
	f.reportSize(t, f.volumePlacement(t), testVolumeSize)
	// The rebuilt cluster has neither the disk nor a list of the backups.
	f.reportDisk(t, &agentv1.PlacementStatus{VolumeBackups: &deploymentv1.VolumeBackups{}})
	if !f.sentHadDisk(t) {
		t.Fatal("the volume is not lost")
	}
	id, err := f.restore(t, nil)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	f.volumeID = id
	if f.sentHadDisk(t) || f.placedVolumeSpec(t, f.clusterID).RestoreFrom == nil {
		t.Error("the new volume does not start with the backup")
	}
}

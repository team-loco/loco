package service

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// sentHadDisk is whether the volume's cluster is told that the volume had a disk.
func (f *volumeFixture) sentHadDisk(t *testing.T) bool {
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
	return payload.AppSpec.VolumeSpec.HadDisk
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

func TestAVolumeCreatedAgainStartsWithoutADisk(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	old := f.volumePlacement(t)
	f.reportSize(t, old, testVolumeSize)
	if err := removePlacement(t.Context(), f.queries, f.volumeID, f.envID, f.clusterID); err != nil {
		t.Fatal(err)
	}
	if err := placePlacement(t.Context(), f.queries, genDb.UpsertPlacementParams{
		ResourceID: f.volumeID, EnvironmentID: f.envID, ClusterID: f.clusterID, Region: testRegion,
		DeploymentID: old.DeploymentID, DesiredSpec: old.DesiredSpec, SecretEnv: old.SecretEnv,
	}); err != nil {
		t.Fatal(err)
	}
	if created := f.volumePlacement(t); created.ID != old.ID || created.VolumeSizeGib != nil {
		t.Fatalf("the volume created again keeps the deleted disk's size %v", created.VolumeSizeGib)
	}
	f.reportSize(t, old, testVolumeSize)
	if f.sentHadDisk(t) {
		t.Fatal("the deleted disk counts as the new volume's")
	}
	f.reportSize(t, f.volumePlacement(t), testVolumeSize)
	if !f.sentHadDisk(t) {
		t.Error("the new volume's disk does not count")
	}
}

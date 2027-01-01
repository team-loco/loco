package service

import (
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var testCopyID = strings.Repeat("a", 64)

// newBackedUpVolume is a volume whose region has reported one copy of it.
func newBackedUpVolume(t *testing.T) *volumeFixture {
	t.Helper()
	f := newVolumeFixture(t)
	f.exec(t, "UPDATE clusters SET volume_backups = true")
	f.reportDisk(t, &agentv1.PlacementStatus{VolumeBackups: testBackups()})
	return f
}

func testBackups() *deploymentv1.VolumeBackups {
	return &deploymentv1.VolumeBackups{Backups: []*deploymentv1.VolumeBackup{{
		Id: testCopyID, CreatedAt: timestamppb.New(time.Unix(1_800_000_000, 0)), SizeBytes: 7,
	}}}
}

func (f *volumeFixture) listBackups(t *testing.T) *resourcev1.ListVolumeBackupsResponse {
	t.Helper()
	listed, err := f.resources.ListVolumeBackups(f.as(t, genDb.ScopeRead), &resourcev1.ListVolumeBackupsRequest{
		ResourceId: f.volumeID.String(), EnvironmentId: f.envID.String(),
	})
	if err != nil {
		t.Fatalf("list backups: %v", err)
	}
	return listed
}

// restore creates a volume from the fixture's copy, after change has had its way with the settings.
func (f *volumeFixture) restore(t *testing.T, change func(*deploymentv1.VolumeSpec)) (uuid.UUID, error) {
	t.Helper()
	spec := &deploymentv1.VolumeSpec{
		Region: testRegion, SizeGib: testVolumeSize,
		RestoreFrom: &deploymentv1.VolumeRestoreSource{VolumeId: f.volumeID.String(), BackupId: testCopyID},
	}
	if change != nil {
		change(spec)
	}
	created, err := f.resources.CreateResource(f.as(t, genDb.ScopeWrite), &resourcev1.CreateResourceRequest{
		WorkspaceId: f.workspaceID(t).String(), Name: "restored", EnvironmentId: f.envID.String(),
		Type: resourcev1.ResourceType_RESOURCE_TYPE_VOLUME,
		Spec: &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Volume{Volume: spec}},
	})
	if err != nil {
		return uuid.Nil, err
	}
	return uuid.MustParse(created.GetResourceId()), nil
}

func TestAVolumesBackupsOutliveItsDisk(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	if got := f.listBackups(t); got.GetEnabled() || got.GetBackups() != nil || got.GetRegionReportedAt() == nil {
		t.Fatalf("before any report: %v, want no list and the region's last heartbeat", got)
	}
	f.exec(t, "UPDATE clusters SET volume_backups = true")
	f.reportDisk(t, &agentv1.PlacementStatus{VolumeBackups: &deploymentv1.VolumeBackups{}})
	if got := f.listBackups(
		t,
	); !got.GetEnabled() || got.GetBackups() == nil ||
		len(got.GetBackups().GetBackups()) != 0 {
		t.Fatalf("after an empty report: %v, want an empty list", got)
	}

	f.reportDisk(t, &agentv1.PlacementStatus{VolumeBackups: testBackups()})
	f.reportDisk(t, &agentv1.PlacementStatus{})
	if got := f.listBackups(t).GetBackups(); !proto.Equal(got, testBackups()) {
		t.Fatalf("backups = %v, want %v", got, testBackups())
	}
	// A new disk in a new cluster has no copies yet; the store still has the old ones.
	lost := &deploymentv1.VolumeBackups{
		Failure: &deploymentv1.VolumeBackupFailure{FailedAt: timestamppb.Now(), Reason: "the region did not answer"},
	}
	f.reportDisk(t, &agentv1.PlacementStatus{VolumeBackups: lost})
	want := testBackups()
	want.Failure = lost.GetFailure()
	if got := f.listBackups(t).GetBackups(); !proto.Equal(got, want) {
		t.Fatalf("backups = %v, want %v", got, want)
	}
	f.reportDisk(t, &agentv1.PlacementStatus{VolumeBackups: testBackups()})
	if got := f.listBackups(t).GetBackups(); got.GetFailure() != nil {
		t.Fatalf("failure = %v, want none after the next report", got.GetFailure())
	}
	f.exec(t, "DELETE FROM cluster_heartbeats")
	if got := f.listBackups(t); got.GetRegionReportedAt() == nil || len(got.GetBackups().GetBackups()) != 1 {
		t.Fatalf("without the region: %v, want the last report", got)
	}
}

func TestAnUnchangedBackupReportIsNotStoredAgain(t *testing.T) {
	t.Parallel()
	f := newBackedUpVolume(t)
	stored := func() (version string) {
		if err := f.pool.QueryRow(t.Context(), "SELECT xmin::text FROM volume_backups").Scan(&version); err != nil {
			t.Fatal(err)
		}
		return version
	}
	before := stored()
	f.reportDisk(t, &agentv1.PlacementStatus{VolumeBackups: testBackups()})
	if after := stored(); after != before {
		t.Fatalf("the row was written again: %s, then %s", before, after)
	}
}

func TestARestoredVolumeIsPlacedWithItsCopy(t *testing.T) {
	t.Parallel()
	f := newBackedUpVolume(t)
	if _, err := f.deleteVolume(t, testVolumeSlug, false); err != nil {
		t.Fatal(err)
	}
	source := f.volumeID
	id, err := f.restore(t, func(spec *deploymentv1.VolumeSpec) {
		spec.RestoreFrom.VolumeId = strings.ToUpper(spec.GetRestoreFrom().GetVolumeId())
	})
	if err != nil {
		t.Fatalf("restore from a volume that is being deleted: %v", err)
	}
	f.volumeID = id
	environment := f.environment(t)
	if !environment.GetVolume().GetRestoring() {
		t.Error("the volume does not say that it is being restored")
	}
	wantFrom := &deploymentv1.VolumeRestoreSource{VolumeId: source.String(), BackupId: testCopyID}
	if err = f.grow(t, testVolumeSize+1, environment.GetRevision()); err != nil {
		t.Fatalf("grow: %v", err)
	}
	if got := f.environment(t).GetSpec().GetVolume().GetRestoreFrom(); !proto.Equal(got, wantFrom) {
		t.Errorf("restore_from after a grow = %v, want %v", got, wantFrom)
	}
	placed := f.placedVolumeSpec(t, f.clusterID)
	if placed.RestoreFrom == nil || placed.RestoreFrom.VolumeID != source.String() ||
		placed.RestoreFrom.BackupID != testCopyID {
		t.Errorf("placed = %+v, want the copy of %s", placed, source)
	}
	f.reportDisk(t, &agentv1.PlacementStatus{VolumeBackups: &deploymentv1.VolumeBackups{}})
	if f.environment(t).GetVolume().GetRestoring() {
		t.Error("the volume still says that it is being restored")
	}
}

// The cluster can learn of the source's deletion before it learns of the new volume.
func TestAVolumeIsKeptWhileAnotherWaitsForItsBackup(t *testing.T) {
	t.Parallel()
	f := newBackedUpVolume(t)
	if _, err := f.deleteVolume(t, testVolumeSlug, false); err != nil {
		t.Fatal(err)
	}
	source := f.volumeID
	restored, err := f.restore(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.deleteVolume(t, testVolumeSlug, true)
	wantDetail(t, err, connect.CodeFailedPrecondition, "restored waits")
	f.exec(
		t,
		"UPDATE resource_environments SET volume_delete_after = now() - interval '1 second' WHERE resource_id = $1",
		source,
	)
	sweep := func() {
		t.Helper()
		if err = NewVolumeSweeper(f.pool, nil).Run(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	sweep()
	if !f.resourceExists(t) {
		t.Fatal("the sweep deleted a volume whose backup is still to be restored")
	}
	f.volumeID = restored
	f.reportDisk(t, &agentv1.PlacementStatus{VolumeBackups: &deploymentv1.VolumeBackups{}})
	f.volumeID = source
	sweep()
	if f.resourceExists(t) {
		t.Fatal("the sweep kept a volume whose backup has been restored")
	}
}

// A region that lost what it stored gets every placement again.
func TestARestoredVolumeIsNotRestoredTwice(t *testing.T) {
	t.Parallel()
	f := newBackedUpVolume(t)
	id, err := f.restore(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.volumeID = id
	sent := func() *locoControllerV1.VolumeSpec {
		t.Helper()
		var placementID uuid.UUID
		if err = f.pool.QueryRow(t.Context(), "SELECT id FROM placements WHERE resource_id = $1", id).
			Scan(&placementID); err != nil {
			t.Fatal(err)
		}
		listed, listErr := listSyncPlacements(t.Context(), f.queries, f.clusterID, []uuid.UUID{placementID})
		if listErr != nil || len(listed) != 1 {
			t.Fatalf("listed = %v, %v", listed, listErr)
		}
		payload, decodeErr := decodePlacement(listed[0].Placement)
		if decodeErr != nil {
			t.Fatal(decodeErr)
		}
		return payload.AppSpec.VolumeSpec
	}
	if sent().RestoreFrom == nil {
		t.Fatal("the region does not learn which backup to restore")
	}
	f.reportDisk(t, &agentv1.PlacementStatus{VolumeBackups: &deploymentv1.VolumeBackups{}})
	if got := sent(); got.RestoreFrom != nil || !got.HadDisk || got.Size == "" {
		t.Fatalf("sent = %+v, want the size and that the volume had a disk", got)
	}
}

func TestARestoreIsRefused(t *testing.T) {
	t.Parallel()
	f := newBackedUpVolume(t)
	for name, test := range map[string]struct {
		change func(*deploymentv1.VolumeSpec)
		code   connect.Code
		detail string
	}{
		"a copy that is gone": {
			func(spec *deploymentv1.VolumeSpec) { spec.RestoreFrom.BackupId = strings.Repeat("b", 64) },
			connect.CodeFailedPrecondition, "no longer exists",
		},
		"a smaller disk": {
			func(spec *deploymentv1.VolumeSpec) { spec.SizeGib-- }, connect.CodeInvalidArgument, testVolumeSlug,
		},
		"an unknown volume": {
			func(spec *deploymentv1.VolumeSpec) { spec.RestoreFrom.VolumeId = uuid.NewString() },
			connect.CodeFailedPrecondition, "does not exist",
		},
	} {
		_, err := f.restore(t, test.change)
		if err == nil {
			t.Fatalf("%s was accepted", name)
		}
		wantDetail(t, err, test.code, test.detail)
	}
	f.exec(
		t,
		"UPDATE resource_environments SET spec = jsonb_set(spec, '{region}', '\"elsewhere\"') WHERE resource_id = $1",
		f.volumeID,
	)
	_, err := f.restore(t, nil)
	wantDetail(t, err, connect.CodeInvalidArgument, "elsewhere")
	f.exec(
		t,
		"UPDATE resource_environments SET spec = jsonb_set(spec, '{region}', to_jsonb($2::text)) WHERE resource_id = $1",
		f.volumeID,
		testRegion,
	)
	f.exec(t, "UPDATE clusters SET volume_backups = false")
	_, err = f.restore(t, nil)
	wantDetail(t, err, connect.CodeFailedPrecondition, "no backup storage")
}

func TestARestoreTakesNoCopyOfAnotherEnvironment(t *testing.T) {
	t.Parallel()
	f := newBackedUpVolume(t)
	source := f.envID
	f.envID = f.addStagingEnvironment(t)
	_, err := f.restore(t, nil)
	wantDetail(t, err, connect.CodeFailedPrecondition, "does not exist in this environment")
	f.envID = source
	if _, err = f.restore(t, nil); err != nil {
		t.Fatalf("restore in the volume's own environment: %v", err)
	}
}

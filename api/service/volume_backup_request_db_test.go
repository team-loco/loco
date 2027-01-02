package service

import (
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/audit"
	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// newRequestFixture is a healthy volume with a disk in a region that makes backups.
func newRequestFixture(t *testing.T) *volumeFixture {
	t.Helper()
	f := newVolumeFixture(t)
	f.exec(t, "UPDATE clusters SET volume_backups = true")
	f.reportUsable(t, f.volumePlacement(t), nil)
	return f
}

// reportUsable reports the volume with its disk, and the last request that its region answered.
func (f *volumeFixture) reportUsable(t *testing.T, placement genDb.Placement, answered *timestamppb.Timestamp) {
	t.Helper()
	f.reportDiskOf(t, placement, &agentv1.PlacementStatus{
		Available: true, Healthy: true, Deployed: true, ReadyReplicas: 1, VolumeSizeGib: new(int32(testVolumeSize)),
		VolumeBackups: &deploymentv1.VolumeBackups{}, VolumeBackupAnsweredAt: answered,
	})
}

func (f *volumeFixture) requestBackup(t *testing.T, scope genDb.Scope) (*timestamppb.Timestamp, error) {
	t.Helper()
	resp, err := f.resources.TriggerVolumeBackup(f.as(t, scope), &resourcev1.TriggerVolumeBackupRequest{
		ResourceId: f.volumeID.String(), EnvironmentId: f.envID.String(),
	})
	return resp.GetRequestedAt(), err
}

func (f *volumeFixture) total(t *testing.T, query string, args ...any) (n int) {
	t.Helper()
	if err := f.pool.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestABackupRequestReachesTheRegionUntilItIsAnswered(t *testing.T) {
	t.Parallel()
	f := newRequestFixture(t)
	before := f.volumePlacement(t)
	requested, err := f.requestBackup(t, genDb.ScopeWrite)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.volumePlacement(t).DesiredRevision; got != before.DesiredRevision+1 {
		t.Errorf("revision = %d, want one after %d", got, before.DesiredRevision)
	}
	if got := f.listBackups(t).GetRequestedAt(); !got.AsTime().Equal(requested.AsTime()) {
		t.Errorf("the list says %v was asked for, want %v", got, requested)
	}
	if got := f.sentVolume(t).BackupRequestedAt; got == nil || !got.Time.Equal(requested.AsTime()) {
		t.Errorf("the cluster is asked at %v, want %v", got, requested)
	}

	again, err := f.requestBackup(t, genDb.ScopeWrite)
	if err != nil || !again.AsTime().Equal(requested.AsTime()) {
		t.Errorf("asked again: %v, %v, want the first request %v", again, err, requested)
	}
	if got := f.volumePlacement(t).DesiredRevision; got != before.DesiredRevision+1 {
		t.Error("asking again placed the volume again")
	}
	f.resize(t, testVolumeSize+1)
	if got := f.sentVolume(t).BackupRequestedAt; got == nil {
		t.Error("a new size forgets the request")
	}

	// A report from before the request, and one about an earlier request.
	f.reportUsable(t, f.volumePlacement(t), nil)
	f.reportUsable(t, f.volumePlacement(t), timestamppb.New(requested.AsTime().Add(-time.Microsecond)))
	if f.listBackups(t).GetRequestedAt() == nil {
		t.Fatal("the request is gone before its backup is made")
	}
	f.reportUsable(t, f.volumePlacement(t), requested)
	if got := f.listBackups(t).GetRequestedAt(); got != nil {
		t.Errorf("the list still says %v was asked for", got)
	}
	if got := f.sentVolume(t).BackupRequestedAt; got != nil {
		t.Errorf("the cluster is still asked at %v", got)
	}
	next, err := f.requestBackup(t, genDb.ScopeWrite)
	if err != nil || !next.AsTime().After(requested.AsTime()) {
		t.Errorf("the next request is at %v, %v, want one after %v", next, err, requested)
	}
	if got := f.total(t, "SELECT count(*) FROM audit_log WHERE action = $1", audit.VolumeBackupTriggered); got != 2 {
		t.Errorf("%d requests in the audit log, want 2", got)
	}
}

func TestABackupRequestIsNoDeployment(t *testing.T) {
	t.Parallel()
	f := newRequestFixture(t)
	const deployments, eventRows = "SELECT count(*) FROM deployment_requests", "SELECT count(*) FROM events"
	deploymentsBefore, eventsBefore := f.total(t, deployments), f.total(t, eventRows)
	healthy := resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY
	f.wantVolumeStatus(t, healthy, "")
	const others = "SELECT COALESCE(sum(desired_revision), 0)::int FROM placements WHERE resource_id <> $1"
	othersBefore := f.total(t, others, f.volumeID)

	stale := f.volumePlacement(t)
	requested, err := f.requestBackup(t, genDb.ScopeWrite)
	if err != nil {
		t.Fatal(err)
	}
	f.wantVolumeStatus(t, healthy, "")
	f.reportUsable(t, stale, nil)
	f.wantVolumeStatus(t, healthy, "")
	f.reportUsable(t, f.volumePlacement(t), nil)
	f.wantVolumeStatus(t, healthy, "")
	f.reportUsable(t, f.volumePlacement(t), requested)
	f.wantVolumeStatus(t, healthy, "")
	if got := f.total(t, deployments); got != deploymentsBefore {
		t.Errorf("%d deployments, want the %d from before", got, deploymentsBefore)
	}
	if got := f.total(t, eventRows); got != eventsBefore {
		t.Errorf("%d events, want the %d from before", got, eventsBefore)
	}
	if got := f.total(t, others, f.volumeID); got != othersBefore {
		t.Error("the request placed another resource again")
	}
}

func TestABackupRequestIsRefused(t *testing.T) {
	t.Parallel()
	f := newRequestFixture(t)
	_, err := f.requestBackup(t, genDb.ScopeRead)
	wantCode(t, err, connect.CodePermissionDenied)

	for _, test := range []struct{ spoil, mend, want string }{
		{
			"UPDATE clusters SET volume_backups = false", "UPDATE clusters SET volume_backups = true",
			"makes no backups",
		},
		{
			"UPDATE cluster_heartbeats SET last_heartbeat = now() - interval '3 days'",
			"UPDATE cluster_heartbeats SET last_heartbeat = now()", "is offline",
		},
		{
			"UPDATE placements SET volume_size_gib = 0", "UPDATE placements SET volume_size_gib = 10",
			"no disk",
		},
		{"UPDATE placements SET volume_size_gib = NULL", "UPDATE placements SET volume_size_gib = 10", "no disk"},
	} {
		f.exec(t, test.spoil)
		_, err = f.requestBackup(t, genDb.ScopeWrite)
		wantDetail(t, err, connect.CodeFailedPrecondition, test.want)
		f.exec(t, test.mend)
	}
	f.exec(t, "UPDATE organizations SET suspended_at = now(), suspension_reason = 'unpaid'")
	_, err = f.requestBackup(t, genDb.ScopeWrite)
	wantDetail(t, err, connect.CodeFailedPrecondition, "suspended")
	f.exec(t, "UPDATE organizations SET suspended_at = NULL, suspension_reason = NULL")
	if _, err = f.deleteVolume(t, testVolumeSlug, false); err != nil {
		t.Fatal(err)
	}
	_, err = f.requestBackup(t, genDb.ScopeWrite)
	wantDetail(t, err, connect.CodeFailedPrecondition, "being deleted")
	if got := f.volumePlacement(t).VolumeBackupRequestedAt; got != nil {
		t.Errorf("a refused request is stored at %v", got)
	}
}

// A region whose agent is older than the API never answers.
func TestABackupRequestWithoutAnAnswerEnds(t *testing.T) {
	t.Parallel()
	f := newRequestFixture(t)
	if _, err := f.requestBackup(t, genDb.ScopeWrite); err != nil {
		t.Fatal(err)
	}
	const age = "UPDATE placements SET volume_backup_requested_at = now() - $1::interval WHERE resource_id = $2"
	f.exec(t, age, "71 hours", f.volumeID)
	if f.listBackups(t).GetRequestedAt() == nil || f.sentVolume(t).BackupRequestedAt == nil {
		t.Error("the request ended while its region can still answer")
	}
	f.exec(t, age, "73 hours", f.volumeID)
	f.reportUsable(t, f.volumePlacement(t), nil)
	if got := f.listBackups(t).GetRequestedAt(); got != nil {
		t.Errorf("the list still says %v was asked for", got)
	}
	if got := f.sentVolume(t).BackupRequestedAt; got != nil {
		t.Errorf("the cluster is still asked at %v", got)
	}
	revision := f.volumePlacement(t).DesiredRevision
	again, err := f.requestBackup(t, genDb.ScopeWrite)
	if err != nil || time.Since(again.AsTime()) > time.Hour {
		t.Fatalf("asked again: %v, %v, want a new request", again, err)
	}
	if got := f.sentVolume(t).BackupRequestedAt; got == nil || !got.Time.Equal(again.AsTime()) {
		t.Errorf("the cluster is asked at %v, want %v", got, again)
	}
	if got := f.volumePlacement(t).DesiredRevision; got != revision+1 {
		t.Errorf("revision = %d, want one after %d", got, revision)
	}
}

func TestARegionThatTakesNoDeploysStillMakesBackups(t *testing.T) {
	t.Parallel()
	f := newRequestFixture(t)
	f.exec(t, "UPDATE clusters SET is_active = false")
	f.exec(t, "UPDATE cluster_heartbeats SET health_status = 'degraded'")
	if _, err := f.requestBackup(t, genDb.ScopeWrite); err != nil {
		t.Errorf("the region refused: %v", err)
	}
}

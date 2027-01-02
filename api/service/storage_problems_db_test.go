package service

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// storageProblems is the since of each problem of the fixture's volume.
func (f *volumeFixture) storageProblems(t *testing.T) map[string]time.Time {
	t.Helper()
	rows, _ := f.pool.Query(t.Context(), //nolint:errcheck // ForEachRow returns the error.
		"SELECT problem, since FROM storage_problems WHERE resource_id = $1", f.volumeID)
	problems := map[string]time.Time{}
	var problem string
	var since time.Time
	if _, err := pgx.ForEachRow(rows, []any{&problem, &since}, func() error {
		problems[problem] = since
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return problems
}

func TestAReportedDiskProblemKeepsItsStart(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	began := time.Now().Add(-time.Hour).Truncate(time.Second)
	report := func(size int32, reason locov1alpha1.ProblemReason, since time.Time) {
		status := &agentv1.PlacementStatus{Available: reason == ""}
		if size > 0 {
			status.VolumeSizeGib = &size
		}
		if reason != "" {
			status.Problem = &agentv1.ProblemReport{Reason: string(reason), Since: timestamppb.New(since)}
		}
		f.reportDisk(t, status)
	}
	report(0, locov1alpha1.ProblemVolumeNotReady, began)
	report(0, locov1alpha1.ProblemVolumeNotReady, began.Add(time.Minute))
	if got := f.storageProblems(t); len(got) != 1 || !got["volume_not_created"].Equal(began) {
		t.Fatalf("problems = %v, want volume_not_created since %s", got, began)
	}
	report(testVolumeSize, "", time.Time{})
	if got := f.storageProblems(t); len(got) != 0 {
		t.Fatalf("problems of a healthy volume = %v", got)
	}
	report(0, locov1alpha1.ProblemVolumeNotReady, began.Add(time.Hour))
	if got := f.storageProblems(t); len(got) != 1 || !got["volume_lost"].Equal(began.Add(time.Hour)) {
		t.Fatalf("problems = %v, want volume_lost since the second failure", got)
	}
}

// A volume has one start of its trouble: a reported problem and applies that gave up can overlap.
func TestAnOverlappingProblemKeepsTheEarlierStart(t *testing.T) {
	t.Parallel()
	failed := time.Now()
	earlier, later := failed.Add(-time.Hour).Truncate(time.Second), failed.Add(time.Hour).Truncate(time.Second)
	type step func(*testing.T, *volumeFixture)
	report := func(since time.Time) step {
		return func(t *testing.T, f *volumeFixture) {
			t.Helper()
			f.reportDisk(t, &agentv1.PlacementStatus{Problem: &agentv1.ProblemReport{
				Reason: string(locov1alpha1.ProblemVolumeNotReady), Since: timestamppb.New(since),
			}})
		}
	}
	heal := func(t *testing.T, f *volumeFixture) {
		t.Helper()
		f.reportDisk(t, &agentv1.PlacementStatus{Available: true})
	}
	apply := func(message string, times int) step {
		return func(t *testing.T, f *volumeFixture) {
			t.Helper()
			server, placement := f.agentServer(), f.volumePlacement(t)
			for range times {
				server.recordApplied(t.Context(), f.clusterID, &agentv1.Applied{
					PlacementId: placement.ID.String(), Revision: placement.DesiredRevision, Error: message,
				})
			}
		}
	}
	giveUp, succeed := apply("refused", testApplyAttempts), apply("", 1)
	for name, test := range map[string]struct {
		steps []step
		// since is zero for the moment the applies gave up.
		since time.Time
	}{
		"applies give up after a report":       {[]step{report(earlier), giveUp}, earlier},
		"a report after applies gave up":       {[]step{giveUp, report(later)}, time.Time{}},
		"an older report after applies":        {[]step{giveUp, report(earlier)}, earlier},
		"the report ends first":                {[]step{report(earlier), giveUp, heal}, earlier},
		"the applies end first":                {[]step{giveUp, report(later), succeed}, time.Time{}},
		"a new problem after both have ended":  {[]step{report(earlier), giveUp, heal, succeed, report(later)}, later},
		"applies give up after a past problem": {[]step{report(earlier), heal, giveUp}, time.Time{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newVolumeFixture(t)
			for _, run := range test.steps {
				run(t, f)
			}
			problems := f.storageProblems(t)
			if len(problems) != 1 {
				t.Fatalf("problems = %v, want one", problems)
			}
			for problem, since := range problems {
				gaveUp := test.since.IsZero() && since.Sub(failed).Abs() < 5*time.Minute
				if !gaveUp && !since.Equal(test.since) {
					t.Errorf("%s since %s, want %s, or about %s when zero", problem, since, test.since, failed)
				}
			}
		})
	}
}

func TestBackupProblemsFollowTheReports(t *testing.T) {
	t.Parallel()
	f := newVolumeFixture(t)
	f.exec(t, "UPDATE clusters SET volume_backups = true, volume_backups_since = now() - interval '9 days'")
	now := time.Now().Truncate(time.Second)
	report := func(madeAt, failedAt time.Time) {
		backups := &deploymentv1.VolumeBackups{
			Backups: []*deploymentv1.VolumeBackup{{Id: testCopyID, CreatedAt: timestamppb.New(madeAt), SizeBytes: 7}},
		}
		if !failedAt.IsZero() {
			backups.Failure = &deploymentv1.VolumeBackupFailure{FailedAt: timestamppb.New(failedAt), Reason: "no space"}
		}
		f.reportDisk(t, &agentv1.PlacementStatus{VolumeSizeGib: new(int32(testVolumeSize)), VolumeBackups: backups})
	}
	old, first := now.Add(-72*time.Hour), now.Add(-2*time.Hour)
	report(old, first)
	report(old, now)
	if got := f.storageProblems(t); len(got) != 1 || !got["backup_failed"].Equal(first) {
		t.Fatalf("problems = %v, want backup_failed since the first failure", got)
	}
	report(old, time.Time{})
	if got := f.storageProblems(t); len(got) != 1 || !got["backup_overdue"].Equal(old) {
		t.Fatalf("problems = %v, want backup_overdue since the last backup", got)
	}
	// A backup someone asked for does not stand in for the daily one.
	f.reportDisk(t, &agentv1.PlacementStatus{
		VolumeSizeGib: new(int32(testVolumeSize)),
		VolumeBackups: &deploymentv1.VolumeBackups{Backups: []*deploymentv1.VolumeBackup{
			{Id: testCopyID, CreatedAt: timestamppb.New(old), SizeBytes: 7},
			{Id: strings.Repeat("b", 64), CreatedAt: timestamppb.New(now), SizeBytes: 7, Manual: true},
		}},
	})
	if got := f.storageProblems(t); !got["backup_overdue"].Equal(old) {
		t.Fatalf("problems = %v, want backup_overdue after a manual backup", got)
	}
	report(now, time.Time{})
	if got := f.storageProblems(t); len(got) != 0 {
		t.Fatalf("problems after a daily backup = %v", got)
	}
}

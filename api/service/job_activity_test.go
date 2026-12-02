package service

import (
	"testing"
	"time"
)

func TestNextJobRunsListTheNextDayAndAtLeastThree(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	got, err := nextJobRuns([]placedSchedule{{Schedule: "*/5 * * * *"}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 288 || !got[0].Equal(now.Add(5*time.Minute)) || !got[287].Equal(now.Add(24*time.Hour)) {
		t.Fatalf("next runs = %d from %v to %v, want 288 five minutes apart through the next 24 hours",
			len(got), got[0], got[len(got)-1])
	}
	weekly, err := nextJobRuns([]placedSchedule{{Schedule: "0 0 * * SUN"}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(weekly) != minNextJobRuns || !weekly[2].Equal(now.Add(21*24*time.Hour)) {
		t.Fatalf("weekly next runs = %v, want the next three Sundays", weekly)
	}
}

func TestNextJobRunsMergeTheSchedulesOfEveryRegion(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	got, err := nextJobRuns([]placedSchedule{{Schedule: "0 */6 * * *"}, {Schedule: "0 0 * * *"}}, now)
	if err != nil {
		t.Fatal(err)
	}
	want := []time.Time{
		now.Add(6 * time.Hour),
		now.Add(12 * time.Hour),
		now.Add(18 * time.Hour),
		now.Add(24 * time.Hour),
	}
	if len(got) != len(want) {
		t.Fatalf("next runs = %v, want %v", got, want)
	}
	for i := range want {
		if !got[i].Equal(want[i]) {
			t.Fatalf("next runs = %v, want %v", got, want)
		}
	}
}

func TestManualJobHasNoNextRuns(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	got, err := nextJobRuns([]placedSchedule{{}}, now)
	if err != nil || len(got) != 0 {
		t.Fatalf("manual next runs = %v, %v", got, err)
	}
	mixed, err := nextJobRuns([]placedSchedule{{}, {Schedule: "@daily"}}, now)
	if err != nil || len(mixed) != minNextJobRuns {
		t.Fatalf("mixed next runs = %v, %v", mixed, err)
	}
}

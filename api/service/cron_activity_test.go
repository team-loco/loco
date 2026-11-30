package service

import (
	"testing"
	"time"

	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func TestNextCronRunsListTheNextDayAndAtLeastThree(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	got, err := nextCronRuns(&resourcev1.CronSpec{Schedule: "*/5 * * * *"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 288 || !got[0].Equal(now.Add(5*time.Minute)) || !got[287].Equal(now.Add(24*time.Hour)) {
		t.Fatalf("next runs = %d from %v to %v, want 288 five minutes apart through the next 24 hours",
			len(got), got[0], got[len(got)-1])
	}
	weekly, err := nextCronRuns(&resourcev1.CronSpec{Schedule: "0 0 * * SUN"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(weekly) != minNextCronRuns || !weekly[2].Equal(now.Add(21*24*time.Hour)) {
		t.Fatalf("weekly next runs = %v, want the next three Sundays", weekly)
	}
}

package service

import (
	"testing"
	"time"

	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const newYork = "America/New_York"

func TestNextCronRunsReadTheScheduleInItsTimeZone(t *testing.T) {
	t.Parallel()
	utc := func(value string) time.Time {
		at, err := time.Parse(time.RFC3339, value)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	cases := []struct {
		name string
		spec *resourcev1.CronSpec
		now  time.Time
		want []time.Time
	}{
		{
			name: "a daily time keeps its local hour across the spring change",
			spec: &resourcev1.CronSpec{Schedule: "0 9 * * *", TimeZone: newYork},
			now:  utc("2026-03-07T00:00:00Z"),
			want: []time.Time{utc("2026-03-07T14:00:00Z"), utc("2026-03-08T13:00:00Z"), utc("2026-03-09T13:00:00Z")},
		},
		{
			name: "a day of the month and a day of the week each match",
			spec: &resourcev1.CronSpec{Schedule: "0 0 13 * FRI"},
			now:  utc("2026-11-30T00:00:00Z"),
			want: []time.Time{utc("2026-12-04T00:00:00Z"), utc("2026-12-11T00:00:00Z"), utc("2026-12-13T00:00:00Z")},
		},
		{
			name: "a paused job has none",
			spec: &resourcev1.CronSpec{Schedule: "0 9 * * *", Paused: true},
			now:  utc("2026-11-30T00:00:00Z"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := nextCronRuns(tc.spec, tc.now)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("next runs = %v, want %v", got, tc.want)
			}
			for i := range got {
				if !got[i].Equal(tc.want[i]) {
					t.Fatalf("next runs = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestNextCronRunsListEveryTimeOfTheNextDay(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	got, err := nextCronRuns(&resourcev1.CronSpec{Schedule: "*/5 * * * *", TimeZone: newYork}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 288 || !got[0].Equal(now.Add(5*time.Minute)) || !got[287].Equal(now.Add(24*time.Hour)) {
		t.Fatalf("next runs = %d from %v to %v, want 288 five minutes apart through the next 24 hours",
			len(got), got[0], got[len(got)-1])
	}
	hourly, err := nextCronRuns(&resourcev1.CronSpec{Schedule: "0 * * * *", TimeZone: newYork}, now)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(hourly); i++ {
		if gap := hourly[i].Sub(hourly[i-1]); gap != time.Hour {
			t.Fatalf(
				"hourly times %v and %v are %s apart across the autumn change, want an hour",
				hourly[i-1],
				hourly[i],
				gap,
			)
		}
	}
}

package v1alpha1

import (
	"errors"
	"testing"
	"time"
)

func TestParseCronScheduleSyntax(t *testing.T) {
	accepted := []string{"* * * * *", "*/5 * * * *", "0 3 * * MON-FRI", "0 0 1 JAN *", "@hourly", "@daily", "@yearly"}
	for _, schedule := range accepted {
		if _, err := ParseCronSchedule(schedule, ""); err != nil {
			t.Errorf("%q rejected: %v", schedule, err)
		}
	}
	rejected := []string{
		"", "* * * *", "0 * * * * *", "61 * * * *", "@every 1m", "@every 10s", "@triggered",
		"CRON_TZ=Europe/Berlin 0 3 * * *", "TZ=UTC 0 3 * * *", "0 0 30 2 *",
	}
	for _, schedule := range rejected {
		if _, err := ParseCronSchedule(schedule, ""); err == nil {
			t.Errorf("%q accepted", schedule)
		}
	}
}

func TestParseCronScheduleTimeZone(t *testing.T) {
	for _, zone := range []string{"Mars/Olympus", "Local"} {
		if _, err := ParseCronSchedule("0 3 * * *", zone); err == nil {
			t.Fatalf("time zone %q accepted", zone)
		}
	}
	schedule, err := ParseCronSchedule("0 3 * * *", "America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	after := time.Date(2027, time.January, 10, 0, 0, 0, 0, time.UTC)
	if got, want := schedule.Next(after), time.Date(2027, time.January, 10, 8, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("Next = %s, want %s (03:00 EST)", got.UTC(), want)
	}
	utc, err := ParseCronSchedule("0 3 * * *", "")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := utc.Next(after), time.Date(2027, time.January, 10, 3, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("UTC Next = %s, want %s", got.UTC(), want)
	}
}

func TestCronScheduleAcrossDaylightSaving(t *testing.T) {
	schedule, err := ParseCronSchedule("30 2 * * *", "America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// 2027-03-14 skips 02:00-03:00 in New York; the 02:30 run still happens once that day.
	day := time.Date(2027, time.March, 14, 0, 0, 0, 0, time.UTC)
	_, _, count := schedule.Due(day, day.Add(24*time.Hour))
	if count != 1 {
		t.Errorf("spring-forward day has %d ticks, want 1", count)
	}
	fallBack, err := ParseCronSchedule("30 1 * * *", "America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// 2027-11-07 repeats 01:00-02:00 in New York, so 01:30 comes twice: 05:30 and 06:30 UTC.
	day = time.Date(2027, time.November, 7, 0, 0, 0, 0, time.UTC)
	first, last, count := fallBack.Due(day, day.Add(24*time.Hour))
	if count != 2 || first.UTC().Hour() != 5 || last.UTC().Hour() != 6 {
		t.Errorf("fall-back day ticks = %s, %s, %d; want 05:30 and 06:30 UTC", first.UTC(), last.UTC(), count)
	}
}

func TestCronScheduleDue(t *testing.T) {
	schedule, err := ParseCronSchedule("*/5 * * * *", "")
	if err != nil {
		t.Fatal(err)
	}
	after := time.Date(2027, time.January, 1, 10, 0, 0, 0, time.UTC)
	first, last, count := schedule.Due(after, after.Add(time.Hour))
	if !first.Equal(after.Add(5*time.Minute)) || !last.Equal(after.Add(time.Hour)) || count != 12 {
		t.Errorf("Due = %s, %s, %d; want 10:05, 11:00, 12", first, last, count)
	}
	first, last, count = schedule.Due(after, after.Add(4*time.Minute))
	if !first.IsZero() || !last.IsZero() || count != 0 {
		t.Errorf("Due before the next tick = %s, %s, %d; want none", first, last, count)
	}
	_, last, count = schedule.Due(after, after.Add(7*time.Minute+30*time.Second))
	if !last.Equal(after.Add(5*time.Minute)) || count != 1 {
		t.Errorf("Due between ticks = %s, %d; want 10:05, 1", last, count)
	}
}

func TestValidateCronScheduleEnforcesTheMinimumInterval(t *testing.T) {
	now := time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC)
	if err := ValidateCronSchedule("*/5 * * * *", "", 5*time.Minute, now); err != nil {
		t.Fatalf("schedule at the minimum rejected: %v", err)
	}
	if err := ValidateCronSchedule("*/5 * * * *", "", 10*time.Minute, now); !errors.Is(err, ErrCronScheduleTooOften) {
		t.Errorf("schedule under the minimum error = %v, want %v", err, ErrCronScheduleTooOften)
	}
	if err := ValidateCronSchedule(
		"@every 1h",
		"",
		time.Minute,
		now,
	); err == nil ||
		errors.Is(err, ErrCronScheduleTooOften) {
		t.Errorf("unparsable schedule error = %v, want a parse error", err)
	}
}

func TestCronScheduleShortestInterval(t *testing.T) {
	from := time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC)
	for schedule, want := range map[string]time.Duration{
		"*/5 * * * *":  5 * time.Minute,
		"0,1 0 * * *":  time.Minute,
		"0 */6 * * *":  6 * time.Hour,
		"@daily":       24 * time.Hour,
		"* * * * *":    time.Minute,
		"0 9,17 * * *": 8 * time.Hour,
	} {
		parsed, err := ParseCronSchedule(schedule, "")
		if err != nil {
			t.Fatal(err)
		}
		if got := parsed.ShortestInterval(from); got != want {
			t.Errorf("%q ShortestInterval = %s, want %s", schedule, got, want)
		}
	}
}

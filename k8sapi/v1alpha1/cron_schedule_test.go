package v1alpha1

import (
	"errors"
	"strings"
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

func TestCronScheduleMatchesTheDayOfTheMonthOrTheDayOfTheWeek(t *testing.T) {
	schedule, err := ParseCronSchedule("0 0 13 * FRI", "")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, time.November, 30, 0, 0, 0, 0, time.UTC)
	want := []time.Time{
		time.Date(2026, time.December, 4, 0, 0, 0, 0, time.UTC),
		time.Date(2026, time.December, 11, 0, 0, 0, 0, time.UTC),
		time.Date(2026, time.December, 13, 0, 0, 0, 0, time.UTC),
	}
	for _, next := range want {
		if at = schedule.Next(at); !at.Equal(next) {
			t.Fatalf("Next = %s, want %s: Fridays and the 13th both match", at, next)
		}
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
	const minimum = 5 * time.Minute
	// A Tuesday in April: the next Monday, month boundary and spring-forward are all ahead.
	now := time.Date(2027, time.April, 6, 12, 0, 0, 0, time.UTC)
	accepted := map[string]string{
		"every five minutes":           "*/5 * * * *",
		"five minutes across the hour": "0,55 * * * *",
		"hourly":                       "@hourly",
		"business hours":               "0,30 9-17 * * 1-5",
		"before and after midnight":    "55 23,0 * * *",
		"once a year":                  "0 0 1 1 *",
	}
	for name, schedule := range accepted {
		if err := ValidateCronSchedule(schedule, "", minimum, now); err != nil {
			t.Errorf("%s %q rejected: %v", name, schedule, err)
		}
	}
	rejected := map[string]struct{ schedule, timeZone string }{
		"every minute":                       {"* * * * *", ""},
		"every two minutes":                  {"*/2 * * * *", ""},
		"three minutes in the hour":          {"0,3 * * * *", ""},
		"three minutes across the hour":      {"58,1 * * * *", ""},
		"every four minutes on Mondays":      {"*/4 * * * 1", ""},
		"across midnight into the 1st":       {"58,1 23,0 1,31 * *", ""},
		"across midnight into Sunday":        {"58,1 23,0 * * 6,0", ""},
		"across the spring-forward hour gap": {"1,58 1,3 * * *", "America/New_York"},
	}
	for name, c := range rejected {
		err := ValidateCronSchedule(c.schedule, c.timeZone, minimum, now)
		if !errors.Is(err, ErrCronScheduleTooOften) || !strings.Contains(err.Error(), "the minimum is 5m0s") {
			t.Errorf("%s %q error = %v, want %v naming 5m0s", name, c.schedule, err, ErrCronScheduleTooOften)
		}
	}
	afterLeapDay := time.Date(2028, time.March, 1, 0, 0, 0, 0, time.UTC)
	err := ValidateCronSchedule("*/2 * 29 2 *", "", minimum, afterLeapDay)
	if !errors.Is(err, ErrCronScheduleTooOften) {
		t.Errorf("leap-day schedule four years out error = %v, want %v", err, ErrCronScheduleTooOften)
	}
	err = ValidateCronSchedule("@every 1h", "", minimum, now)
	if err == nil || errors.Is(err, ErrCronScheduleTooOften) {
		t.Errorf("unparsable schedule error = %v, want a parse error", err)
	}
}

func TestManualScheduleValidatesTimeZone(t *testing.T) {
	for _, zone := range []string{"", "UTC", "Europe/Berlin"} {
		if err := ValidateCronSchedule("", zone, time.Minute, time.Now()); err != nil {
			t.Fatalf("zone %q: %v", zone, err)
		}
	}
	for _, zone := range []string{"Local", "Not/AZone"} {
		if err := ValidateCronSchedule("", zone, time.Minute, time.Now()); err == nil {
			t.Fatalf("zone %q accepted", zone)
		}
	}
}

package v1alpha1

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // every binary that evaluates schedules carries the same zone rules

	cron "github.com/netresearch/go-cron"
)

const (
	// intervalHorizon is one year from the first tick; a gap that recurs less often than yearly passes.
	intervalHorizon = 366 * 24 * time.Hour
	// maxDueCount bounds how many ticks Due counts after a long outage.
	maxDueCount = 1_000_000
)

var (
	// ErrCronScheduleTooOften is a schedule whose ticks come closer than the installation allows.
	ErrCronScheduleTooOften = errors.New("schedule runs too often")

	errScheduleTimeZonePrefix = errors.New("schedule must not set a time zone; use timeZone")
	errScheduleNeverFires     = errors.New("schedule never fires")
	errScheduleLocalZone      = errors.New("timeZone Local depends on the host; use an IANA zone")

	cronParser = cron.MustNewParser(
		cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor | cron.DowOrDom | cron.StepWildcard,
	)
	zonePrefixes = []string{"TZ=", "CRON_TZ="}
)

// CronSchedule is a parsed cron schedule read in its time zone.
// +kubebuilder:object:generate=false
type CronSchedule struct {
	schedule *cron.SpecSchedule
}

// ParseCronSchedule parses a five-field expression or macro in an IANA time zone; empty means UTC.
func ParseCronSchedule(schedule, timeZone string) (CronSchedule, error) {
	expression := strings.TrimSpace(schedule)
	for _, prefix := range zonePrefixes {
		if strings.HasPrefix(expression, prefix) {
			return CronSchedule{}, errScheduleTimeZonePrefix
		}
	}
	if timeZone == "" {
		timeZone = "UTC"
	}
	if err := validateScheduleTimeZone(timeZone); err != nil {
		return CronSchedule{}, err
	}
	parsed, err := cronParser.Parse("CRON_TZ=" + timeZone + " " + expression)
	if err != nil {
		return CronSchedule{}, fmt.Errorf("schedule %q: %w", schedule, err)
	}
	spec, ok := parsed.(*cron.SpecSchedule)
	if !ok {
		return CronSchedule{}, fmt.Errorf("schedule %q is not a calendar schedule", schedule)
	}
	result := CronSchedule{schedule: spec}
	if result.Next(time.Now()).IsZero() {
		return CronSchedule{}, errScheduleNeverFires
	}
	return result, nil
}

func validateScheduleTimeZone(timeZone string) error {
	if timeZone == "" {
		return nil
	}
	if timeZone == "Local" {
		return errScheduleLocalZone
	}
	if _, err := time.LoadLocation(timeZone); err != nil {
		return fmt.Errorf("timeZone %q is not an IANA time zone", timeZone)
	}
	return nil
}

// ValidateCronSchedule parses a schedule and checks its ticks in the year from its next tick are at
// least minInterval apart.
func ValidateCronSchedule(schedule, timeZone string, minInterval time.Duration, now time.Time) error {
	if (&JobSpec{Schedule: schedule}).Manual() {
		return validateScheduleTimeZone(timeZone)
	}
	parsed, err := ParseCronSchedule(schedule, timeZone)
	if err != nil {
		return err
	}
	if gap, found := parsed.gapUnder(now, minInterval); found {
		return fmt.Errorf(
			"%w: schedule %q runs %s apart, the minimum is %s",
			ErrCronScheduleTooOften,
			schedule,
			gap,
			minInterval,
		)
	}
	return nil
}

// Next returns the first tick after t, or the zero time when none follows.
func (s CronSchedule) Next(t time.Time) time.Time {
	return s.schedule.Next(t)
}

// gapUnder returns the first gap shorter than limit between consecutive ticks in the year from the
// first tick after t.
func (s CronSchedule) gapUnder(t time.Time, limit time.Duration) (time.Duration, bool) {
	previous := s.Next(t)
	end := previous.Add(intervalHorizon)
	for !previous.IsZero() && previous.Before(end) {
		next := s.Next(previous)
		if !next.IsZero() && next.Sub(previous) < limit {
			return next.Sub(previous), true
		}
		previous = next
	}
	return 0, false
}

// Ticks returns the newest limit ticks in [first, last], oldest first.
func (s CronSchedule) Ticks(first, last time.Time, limit int) []time.Time {
	var ticks []time.Time
	for at := last; len(ticks) < limit && !at.IsZero() && !at.Before(first); at = s.schedule.Prev(at) {
		ticks = append(ticks, at)
	}
	slices.Reverse(ticks)
	return ticks
}

// Due returns the first and the newest tick in (after, until] and how many there are, counting
// at most maxDueCount.
func (s CronSchedule) Due(after, until time.Time) (first, last time.Time, count int) {
	first = s.Next(after)
	if first.IsZero() || first.After(until) {
		return time.Time{}, time.Time{}, 0
	}
	last = s.schedule.Prev(until.Add(time.Second))
	if last.After(until) {
		last = s.schedule.Prev(last)
	}
	count = cron.CountWithLimit(s.schedule, after, last.Add(time.Second), maxDueCount)
	return first, last, count
}

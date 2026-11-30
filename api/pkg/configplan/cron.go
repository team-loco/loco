package configplan

import (
	"maps"
	"strconv"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/observabilityconfig"
)

const (
	pathSchedule = "schedule"
	pathTimezone = "timezone"
	pathTimeout  = "timeout"
	pathRetries  = "retries"
	pathPaused   = "paused"

	defaultTimezone = "UTC"
)

// Cron is the schedule and run limits of a cron job. Timeout and Retries are nil when the API
// default applies.
type Cron struct {
	Schedule string
	Timezone string
	Timeout  *int32
	Retries  *int32
	Paused   bool
}

func cronFileState(cron locofile.Cron, pinnedImage string) State {
	observability := observabilityconfig.Defaults()
	if settings := cron.Observability; settings != nil {
		observability = observabilityconfig.Resolve(nil, &deploymentv1.ObservabilityConfig{
			InjectOtel: settings.InjectOtel,
		})
	}
	state := State{
		Observability: observability,
		Image:         pinnedImage,
		Command:       cron.Command,
		Args:          cron.Args,
		Env:           maps.Clone(cron.Env),
		Regions:       make(map[string]Region, len(cron.Regions)),
		Cron: &Cron{
			Schedule: cron.Schedule,
			Timezone: cron.Timezone,
			Timeout:  cron.Timeout,
			Retries:  cron.Retries,
			Paused:   cron.Paused,
		},
	}
	if state.Cron.Timezone == "" {
		state.Cron.Timezone = defaultTimezone
	}
	if pinnedImage == "" {
		state.Dockerfile = firstSet(cron.Dockerfile, locofile.DefaultDockerfile)
		state.Context = firstSet(cron.Context, locofile.DefaultContext)
	}
	for name, region := range cron.Regions {
		state.Regions[name] = Region{CPU: region.CPU, Memory: region.Memory}
	}
	return state
}

func flattenCron(cron *Cron, fields map[string]string) {
	fields[pathSchedule] = cron.Schedule
	fields[pathTimezone] = cron.Timezone
	fields[pathPaused] = strconv.FormatBool(cron.Paused)
	if cron.Timeout != nil {
		fields[pathTimeout] = formatInt(*cron.Timeout)
	}
	if cron.Retries != nil {
		fields[pathRetries] = formatInt(*cron.Retries)
	}
}

func firstSet(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}

package configplan

import (
	"fmt"
	"maps"
	"strconv"
	"time"

	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/observabilityconfig"
)

// PathPaused is the plan path of a cron job's pause.
const PathPaused = "paused"

const (
	pathSchedule = "schedule"
	pathTimezone = "timezone"
	pathTimeout  = "timeout"
	pathRetries  = "retries"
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
			Timezone: servicedefaults.FirstSet(cron.Timezone, converter.CronTimeZoneUTC),
			Timeout:  cron.Timeout,
			Retries:  cron.Retries,
			Paused:   cron.Paused,
		},
	}
	if pinnedImage == "" {
		state.Dockerfile = servicedefaults.FirstSet(cron.Dockerfile, locofile.DefaultDockerfile)
		state.Context = servicedefaults.FirstSet(cron.Context, locofile.DefaultContext)
	}
	for name, region := range cron.Regions {
		state.Regions[name] = CronRegion(region.CPU, region.Memory)
	}
	return state
}

func flattenCron(cron *Cron, fields map[string]string) {
	fields[pathSchedule] = cron.Schedule
	fields[pathTimezone] = cron.Timezone
	fields[PathPaused] = strconv.FormatBool(cron.Paused)
	if cron.Timeout != nil {
		fields[pathTimeout] = formatInt(*cron.Timeout)
	}
	if cron.Retries != nil {
		fields[pathRetries] = formatInt(*cron.Retries)
	}
}

// validateSchedule checks that a cron job's schedule parses in its time zone and leaves at least
// minInterval seconds between runs.
func validateSchedule(name string, cron *Cron, minInterval int32, now time.Time) []Error {
	parsed, err := locoControllerV1.ParseCronSchedule(cron.Schedule, cron.Timezone)
	if err != nil {
		return []Error{{Service: name, Path: pathSchedule, Err: err}}
	}
	limit := time.Duration(minInterval) * time.Second
	if shortest := parsed.ShortestInterval(now); shortest < limit {
		tooOften := fmt.Errorf(
			"%w: it runs every %s and the shortest interval allowed is %s",
			ErrScheduleTooOften,
			shortest,
			limit,
		)
		return []Error{{Service: name, Path: pathSchedule, Err: tooOften}}
	}
	return nil
}

// CronRegion is a cron job's region: one run at a time, so it holds room for one replica.
func CronRegion(cpu, memory string) Region {
	return Region{CPU: cpu, Memory: memory, MinReplicas: 1, MaxReplicas: 1}
}

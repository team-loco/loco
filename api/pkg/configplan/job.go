package configplan

import (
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

// PathPaused is the plan path of a job's pause.
const PathPaused = "paused"

const (
	pathSchedule = "schedule"
	pathTimezone = "timezone"
	pathTimeout  = "timeout"
	pathRetries  = "retries"
)

// Job is the schedule and run limits of a job. Timeout and Retries are nil when the API
// default applies.
type Job struct {
	Schedule string
	Timezone string
	Timeout  *int32
	Retries  *int32
	Paused   bool
}

func jobFileState(job locofile.Job, pinnedImage string) State {
	observability := observabilityconfig.Defaults()
	if settings := job.Observability; settings != nil {
		observability = observabilityconfig.Resolve(nil, &deploymentv1.ObservabilityConfig{
			InjectOtel:    settings.InjectOtel,
			TraceSampling: settings.TraceSampling,
		})
	}
	state := State{
		Observability: observability,
		Image:         pinnedImage,
		Command:       job.Command,
		Args:          job.Args,
		Env:           maps.Clone(job.Env),
		Regions:       make(map[string]Region, len(job.Regions)),
		Job: &Job{
			Schedule: job.Schedule,
			Timezone: servicedefaults.FirstSet(job.Timezone, converter.JobTimeZoneUTC),
			Timeout:  job.Timeout,
			Retries:  job.Retries,
			Paused:   job.Paused,
		},
	}
	if pinnedImage == "" {
		state.Dockerfile = servicedefaults.FirstSet(job.Dockerfile, locofile.DefaultDockerfile)
		state.Context = servicedefaults.FirstSet(job.Context, locofile.DefaultContext)
	}
	for name, region := range job.Regions {
		state.Regions[name] = JobRegion(region.CPU, region.Memory)
	}
	return state
}

func flattenJob(job *Job, fields map[string]string) {
	fields[pathSchedule] = job.Schedule
	fields[pathTimezone] = job.Timezone
	fields[PathPaused] = strconv.FormatBool(job.Paused)
	if job.Timeout != nil {
		fields[pathTimeout] = formatInt(*job.Timeout)
	}
	if job.Retries != nil {
		fields[pathRetries] = formatInt(*job.Retries)
	}
}

// validateSchedule checks that a job's schedule parses in its time zone and leaves at least
// minInterval seconds between runs.
func validateSchedule(name string, job *Job, minInterval int32, now time.Time) []Error {
	limit := time.Duration(minInterval) * time.Second
	if err := locoControllerV1.ValidateCronSchedule(job.Schedule, job.Timezone, limit, now); err != nil {
		return []Error{{Service: name, Path: pathSchedule, Err: err}}
	}
	return nil
}

// JobRegion is a job's region: one run at a time, so it holds room for one replica.
func JobRegion(cpu, memory string) Region {
	return Region{CPU: cpu, Memory: memory, MinReplicas: 1, MaxReplicas: 1}
}

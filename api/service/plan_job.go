package service

import (
	"context"
	"fmt"
	"maps"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/observabilityconfig"
)

// liveJobState is a job as the environment runs it: its configuration, and the container
// of its newest live deployment.
func liveJobState(
	ctx context.Context,
	queries genDb.Querier,
	res genDb.Resource,
	spec *resourcev1.JobSpec,
	deployments []liveDeployment,
) (configplan.State, error) {
	state := configplan.State{
		Observability: observabilityconfig.Resolve(spec.GetObservability(), nil),
		Regions:       make(map[string]configplan.Region, len(spec.GetRegions())),
		Job: &configplan.Job{
			Schedule: spec.GetSchedule(),
			Timezone: servicedefaults.FirstSet(spec.GetTimeZone(), converter.JobTimeZoneUTC),
			Timeout:  spec.TimeoutSeconds,
			Retries:  spec.Retries,
			Paused:   spec.GetPaused(),
		},
	}
	for region, target := range spec.GetRegions() {
		if target.GetEnabled() {
			state.Regions[region] = configplan.JobRegion(target.GetCpu(), target.GetMemory())
		}
	}
	if len(deployments) == 0 {
		return state, nil
	}
	newest := deployments[0]
	deploymentSpec, err := converter.StoredDeploymentSpec(newest.Deployment, res.Type)
	if err != nil {
		return configplan.State{}, fmt.Errorf("deployment %s spec: %w", newest.ID, err)
	}
	job := deploymentSpec.GetJob()
	deployedSchedule(state.Job, job)
	state.Observability = observabilityconfig.Resolve(spec.GetObservability(), job.GetObservability())
	state.Command = job.GetCommand()
	state.Args = job.GetArgs()
	state.Env = maps.Clone(job.GetEnv())
	if err = setLiveSource(ctx, queries, &state, job.GetBuild()); err != nil {
		return configplan.State{}, fmt.Errorf("deployment %s build: %w", newest.ID, err)
	}
	return state, nil
}

// deployedSchedule replaces the configured schedule with the one the newest version runs, which
// differs after a rollback. Timeout and retries the configuration leaves to the API default stay
// unset; the pause belongs to the environment, not the version.
func deployedSchedule(state *configplan.Job, version *deploymentv1.JobDeploymentSpec) {
	state.Schedule = version.GetSchedule()
	state.Timezone = servicedefaults.FirstSet(version.GetTimeZone(), converter.JobTimeZoneUTC)
	if state.Timeout != nil {
		state.Timeout = version.TimeoutSeconds
	}
	if state.Retries != nil {
		state.Retries = version.Retries
	}
}

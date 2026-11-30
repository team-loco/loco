package service

import (
	"errors"
	"fmt"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/converter"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// cronSpecFor is a cron job's environment configuration as the file declares it.
func cronSpecFor(state configplan.State) *resourcev1.CronSpec {
	regions := make(map[string]*resourcev1.RegionTarget, len(state.Regions))
	for name, region := range state.Regions {
		regions[name] = &resourcev1.RegionTarget{Enabled: true, Cpu: region.CPU, Memory: region.Memory}
	}
	return &resourcev1.CronSpec{
		Regions:        regions,
		Schedule:       state.Cron.Schedule,
		TimeZone:       state.Cron.Timezone,
		Paused:         state.Cron.Paused,
		TimeoutSeconds: state.Cron.Timeout,
		Retries:        state.Cron.Retries,
		Observability:  state.Observability.Proto(),
	}
}

// cronVersion is the deployment snapshot of a cron job: its container from the file merged with
// the environment's schedule and the API defaults.
func (a *applier) cronVersion(
	res genDb.Resource,
	config genDb.ResourceEnvironment,
	state configplan.State,
	regions []string,
	build *deploymentv1.BuildSource,
) (*deploymentv1.CronDeploymentSpec, error) {
	resourceSpec, err := converter.DeserializeResourceSpec(config.Spec, res.Type)
	if err != nil {
		return nil, fmt.Errorf("decode resource environment spec: %w", err)
	}
	request := &deploymentv1.CronDeploymentSpec{
		Build:         build,
		Env:           state.Env,
		Command:       state.Command,
		Args:          state.Args,
		Observability: state.Observability.Proto(),
	}
	merged, err := converter.MergeCronDeploymentSpec(
		resourceSpec,
		&deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Cron{Cron: request}},
		regions,
		a.defaults,
	)
	if errors.Is(err, converter.ErrRegionNotFound) || errors.Is(err, converter.ErrRegionDisabled) {
		return nil, &invalidInputError{public: publicInvalidRequest, err: err}
	}
	if err != nil {
		return nil, fmt.Errorf("%w: merge cron deployment spec: %w", errDesiredSpec, err)
	}
	snapshot := merged.GetCron()
	for _, target := range snapshot.GetRegions() {
		if sizeErr := validateSize(target.GetCpu(), target.GetMemory()); sizeErr != nil {
			return nil, &invalidInputError{public: publicInvalidRequest, err: sizeErr}
		}
	}
	scheduleErr := validateCronSchedule(snapshot.GetSchedule(), snapshot.GetTimeZone(), a.defaults.CronMinInterval)
	if scheduleErr != nil {
		return nil, scheduleErr
	}
	return snapshot, nil
}

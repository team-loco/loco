package service

import (
	"context"
	"fmt"
	"maps"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/observabilityconfig"
)

// liveCronState is a cron job as the environment runs it: its configuration, and the container
// of its newest live deployment.
func liveCronState(
	ctx context.Context,
	queries genDb.Querier,
	res genDb.Resource,
	spec *resourcev1.CronSpec,
	deployments []liveDeployment,
) (configplan.State, error) {
	state := configplan.State{
		Observability: observabilityconfig.Resolve(spec.GetObservability(), nil),
		Regions:       make(map[string]configplan.Region, len(spec.GetRegions())),
		Cron: &configplan.Cron{
			Schedule: spec.GetSchedule(),
			Timezone: servicedefaults.FirstSet(spec.GetTimeZone(), converter.CronTimeZoneUTC),
			Timeout:  spec.TimeoutSeconds,
			Retries:  spec.Retries,
			Paused:   spec.GetPaused(),
		},
	}
	for region, target := range spec.GetRegions() {
		if target.GetEnabled() {
			state.Regions[region] = configplan.Region{CPU: target.GetCpu(), Memory: target.GetMemory()}
		}
	}
	if len(deployments) == 0 {
		return state, nil
	}
	newest := deployments[0]
	deploymentSpec, err := converter.DeserializeDeploymentSpec(newest.Spec, res.Type)
	if err != nil {
		return configplan.State{}, fmt.Errorf("deployment %s spec: %w", newest.ID, err)
	}
	cron := deploymentSpec.GetCron()
	state.Observability = observabilityconfig.Resolve(spec.GetObservability(), cron.GetObservability())
	state.Command = cron.GetCommand()
	state.Args = cron.GetArgs()
	state.Env = maps.Clone(cron.GetEnv())
	if err = setLiveSource(ctx, queries, &state, cron.GetBuild()); err != nil {
		return configplan.State{}, fmt.Errorf("deployment %s build: %w", newest.ID, err)
	}
	return state, nil
}

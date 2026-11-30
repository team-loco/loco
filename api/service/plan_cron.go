package service

import (
	"context"
	"fmt"
	"maps"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/converter"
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
			Timezone: spec.GetTimeZone(),
			Timeout:  spec.TimeoutSeconds,
			Retries:  spec.Retries,
			Paused:   spec.GetPaused(),
		},
	}
	if state.Cron.Timezone == "" {
		state.Cron.Timezone = converter.CronTimeZoneUTC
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
	build := cron.GetBuild()
	switch build.GetType() {
	case buildSourceTypeImage:
		state.Image = build.GetImage()
	case buildSourceTypeDockerfile:
		deployed, buildErr := deployedBuild(ctx, queries, build)
		if buildErr != nil {
			return configplan.State{}, fmt.Errorf("deployment %s build: %w", newest.ID, buildErr)
		}
		state.Dockerfile = deployed.DockerfilePath
		state.Context = deployed.Context
	}
	return state, nil
}

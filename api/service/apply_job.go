package service

import (
	"fmt"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/converter"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// jobSpecFor is a job's environment configuration as the file declares it.
func jobSpecFor(state configplan.State, kept *deploymentv1.BuildSource) *resourcev1.JobSpec {
	regions := make(map[string]*resourcev1.RegionTarget, len(state.Regions))
	for name, region := range state.Regions {
		regions[name] = &resourcev1.RegionTarget{Enabled: true, Cpu: region.CPU, Memory: region.Memory}
	}
	return &resourcev1.JobSpec{
		Regions:        regions,
		Schedule:       state.Job.Schedule,
		TimeZone:       state.Job.Timezone,
		Paused:         state.Job.Paused,
		TimeoutSeconds: state.Job.Timeout,
		Retries:        state.Job.Retries,
		Observability:  state.Observability.Proto(),
		Run:            stateRun(state, kept),
	}
}

// jobVersion is the deployment snapshot of a job: its container from the file merged with
// the environment's schedule and the API defaults.
func (a *applier) jobVersion(
	res genDb.Resource,
	config genDb.ResourceEnvironment,
	state configplan.State,
	regions []string,
	build *deploymentv1.BuildSource,
) (*deploymentv1.JobDeploymentSpec, error) {
	resourceSpec, err := converter.DeserializeResourceSpec(config.Spec, res.Type)
	if err != nil {
		return nil, fmt.Errorf("decode resource environment spec: %w", err)
	}
	request := &deploymentv1.JobDeploymentSpec{
		Build:         build,
		Env:           state.Env,
		Command:       state.Command,
		Args:          state.Args,
		Observability: state.Observability.Proto(),
	}
	return jobDeploymentSnapshot(
		resourceSpec,
		&deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Job{Job: request}},
		regions,
		nil,
		a.defaults,
	)
}

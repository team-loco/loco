package converter

import (
	"fmt"
	"slices"

	"github.com/team-loco/loco/api/pkg/servicedefaults"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/observabilityconfig"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// ProtoToJobSpec converts one region of a job deployment snapshot to the controller's JobSpec,
// without the pause and runs the environment adds.
func ProtoToJobSpec(spec *deploymentv1.JobDeploymentSpec, region string) (*locoControllerV1.JobSpec, error) {
	target, ok := spec.GetRegions()[region]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrRegionNotFound, region)
	}
	return &locoControllerV1.JobSpec{
		Container: locoControllerV1.ContainerSpec{
			Platform:      spec.GetPlatform(),
			Observability: controllerObservability(spec.GetObservability()),
			Image:         spec.GetBuild().GetImage(),
			Command:       spec.GetCommand(),
			Args:          spec.GetArgs(),
			Env:           spec.GetEnv(),
		},
		Resources:      locoControllerV1.ContainerResources{CPU: target.GetCpu(), Memory: target.GetMemory()},
		Schedule:       spec.GetSchedule(),
		TimeZone:       spec.GetTimeZone(),
		TimeoutSeconds: spec.GetTimeoutSeconds(),
		Retries:        spec.GetRetries(),
	}, nil
}

// JobTimeZoneUTC is the time zone a job's schedule is read in when it sets none.
const JobTimeZoneUTC = "UTC"

// MergeJobDeploymentSpec merges a request's job deployment spec with the environment's job
// configuration and the API's defaults, like MergeDeploymentSpec. The merged spec sizes exactly
// the target regions and carries the schedule, time zone, timeout and retries in full.
func MergeJobDeploymentSpec(
	config *resourcev1.JobSpec,
	request *deploymentv1.JobDeploymentSpec,
	regions []string,
	defaults servicedefaults.Defaults,
) (*deploymentv1.JobDeploymentSpec, error) {
	for region := range request.GetRegions() {
		if !slices.Contains(regions, region) {
			return nil, fmt.Errorf("%w: %s", ErrRegionNotTargeted, region)
		}
	}
	targets := make(map[string]*deploymentv1.RegionDeploymentTarget, len(regions))
	for _, region := range regions {
		target, ok := config.GetRegions()[region]
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrRegionNotFound, region)
		}
		if !target.GetEnabled() {
			return nil, fmt.Errorf("%w: %s", ErrRegionDisabled, region)
		}
		size := defaults.Fill(target, request.GetRegions()[region])
		targets[region] = &deploymentv1.RegionDeploymentTarget{Cpu: &size.CPU, Memory: &size.Memory}
	}
	timeout := servicedefaults.FirstSet(request.GetTimeoutSeconds(), config.GetTimeoutSeconds(), defaults.JobTimeout)
	retries := config.GetRetries()
	if request.Retries != nil {
		retries = request.GetRetries()
	}
	schedule := config.GetSchedule()
	if request.Schedule != nil {
		schedule = request.GetSchedule()
	}
	merged := &deploymentv1.JobDeploymentSpec{
		Build:          request.GetBuild(),
		Env:            request.GetEnv(),
		Command:        request.GetCommand(),
		Args:           request.GetArgs(),
		Platform:       servicedefaults.FirstSet(request.GetPlatform(), string(defaults.TargetPlatform)),
		Observability:  observabilityconfig.Resolve(config.GetObservability(), request.GetObservability()).Proto(),
		Regions:        targets,
		Schedule:       &schedule,
		TimeZone:       servicedefaults.FirstSet(request.GetTimeZone(), config.GetTimeZone(), JobTimeZoneUTC),
		TimeoutSeconds: &timeout,
		Retries:        &retries,
	}
	return merged, nil
}

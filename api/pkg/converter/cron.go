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

// ProtoToCronSpec converts one region of a cron deployment snapshot to the controller's CronSpec,
// without the pause and runs the environment adds.
func ProtoToCronSpec(spec *deploymentv1.CronDeploymentSpec, region string) (*locoControllerV1.CronSpec, error) {
	target, ok := spec.GetRegions()[region]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrRegionNotFound, region)
	}
	return &locoControllerV1.CronSpec{
		Container: locoControllerV1.ContainerSpec{
			Platform: spec.GetPlatform(),
			Observability: locoControllerV1.ObservabilityConfig{
				InjectOtel: observabilityconfig.Resolve(nil, spec.GetObservability()).InjectOtel,
			},
			Image:   spec.GetBuild().GetImage(),
			Command: spec.GetCommand(),
			Args:    spec.GetArgs(),
			Env:     spec.GetEnv(),
		},
		Resources:      locoControllerV1.ContainerResources{CPU: target.GetCpu(), Memory: target.GetMemory()},
		Schedule:       spec.GetSchedule(),
		TimeZone:       spec.GetTimeZone(),
		TimeoutSeconds: spec.GetTimeoutSeconds(),
		Retries:        spec.GetRetries(),
	}, nil
}

// CronTimeZoneUTC is the time zone a cron job's schedule is read in when it sets none.
const CronTimeZoneUTC = "UTC"

// MergeCronDeploymentSpec merges a request's cron deployment spec with the environment's cron
// configuration and the API's defaults, like MergeDeploymentSpec. The merged spec sizes exactly
// the target regions and carries the schedule, time zone, timeout and retries in full.
func MergeCronDeploymentSpec(
	config *resourcev1.CronSpec,
	request *deploymentv1.CronDeploymentSpec,
	regions []string,
	defaults servicedefaults.Defaults,
) (*deploymentv1.CronDeploymentSpec, error) {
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
	timeout := servicedefaults.FirstSet(request.GetTimeoutSeconds(), config.GetTimeoutSeconds(), defaults.CronTimeout)
	retries := config.GetRetries()
	if request.Retries != nil {
		retries = request.GetRetries()
	}
	merged := &deploymentv1.CronDeploymentSpec{
		Build:          request.GetBuild(),
		Env:            request.GetEnv(),
		Command:        request.GetCommand(),
		Args:           request.GetArgs(),
		Platform:       servicedefaults.FirstSet(request.GetPlatform(), string(defaults.TargetPlatform)),
		Observability:  observabilityconfig.Resolve(config.GetObservability(), request.GetObservability()).Proto(),
		Regions:        targets,
		Schedule:       servicedefaults.FirstSet(request.GetSchedule(), config.GetSchedule()),
		TimeZone:       servicedefaults.FirstSet(request.GetTimeZone(), config.GetTimeZone(), CronTimeZoneUTC),
		TimeoutSeconds: &timeout,
		Retries:        &retries,
	}
	return merged, nil
}

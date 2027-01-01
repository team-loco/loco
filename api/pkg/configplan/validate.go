package configplan

import (
	"fmt"
	"slices"

	"github.com/team-loco/loco/api/pkg/appdomain"

	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// validateDesired checks a service as the apply would write it, with the defaults filled in,
// against the rules the controller applies to an Application, so a value no deployment could
// use is a plan error at its field path rather than a failure during the apply.
func validateDesired(name string, desired State) []Error {
	var errs []Error
	add := func(path string, err error) {
		if err != nil {
			errs = append(errs, Error{Service: name, Path: path, Err: err})
		}
	}

	add(pathCommand, locoControllerV1.ValidateCommand(desired.Command))
	add(pathArgs, locoControllerV1.ValidateArgs(desired.Args))
	if desired.Port != nil {
		add(pathPort, locoControllerV1.ValidatePort(*desired.Port))
	}
	if desired.Health != nil {
		health := locoControllerV1.HealthCheckSpec{
			Path:               desired.Health.Path,
			Interval:           desired.Health.Interval,
			Timeout:            desired.Health.Timeout,
			FailThreshold:      desired.Health.FailThreshold,
			StartupGracePeriod: desired.Health.StartupGracePeriod,
		}
		add(pathHealth, health.Validate())
	}

	if desired.Routing != nil {
		add(pathRouting, locoControllerV1.ValidateRoute(desired.Routing.PathPrefix, desired.Routing.IdleTimeout))
	}
	add(pathEnv, locoControllerV1.ValidateEnv(desired.Env))
	if mount := desired.Mount; mount != nil {
		placed := locoControllerV1.VolumeMount{VolumeID: mount.Name, Path: mount.Path, User: mount.User}
		add(PathVolume, placed.Validate())
	}
	if len(desired.Domains) > 1 {
		add(pathDomains, ErrTooManyDomains)
	}
	return errs
}

func validateRegion(name string, target Region, clusters []appdomain.Cluster) error {
	if !slices.ContainsFunc(clusters, func(cluster appdomain.Cluster) bool { return cluster.Region == name }) {
		return fmt.Errorf("%w: %s", ErrUnknownRegion, name)
	}
	return ValidateSize(target)
}

// ValidateSize checks a region's size and scaling against the rules the controller applies.
func ValidateSize(target Region) error {
	var scalers locoControllerV1.ScalersSpec
	if target.Autoscaling != nil {
		scalers = locoControllerV1.ScalersSpec{
			Enabled:   true,
			CPUTarget: target.Autoscaling.CPUTarget,
		}
	}
	resources := locoControllerV1.ResourcesSpec{
		CPU:      target.CPU,
		Memory:   target.Memory,
		Replicas: locoControllerV1.ReplicasSpec{Min: target.MinReplicas, Max: target.MaxReplicas},
		Scalers:  scalers,
	}
	return resources.Validate()
}

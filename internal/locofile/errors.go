package locofile

import (
	"errors"
	"fmt"
)

var (
	ErrServiceNotFound    = errors.New("service is not in the file")
	ErrNotSupportedYet    = errors.New("not supported yet")
	ErrUnsupportedVersion = errors.New("version must be 1")
	ErrPartialRequired    = errors.New("partial is required")
	ErrNothingDeclared    = errors.New(
		"one of them is required; a missing one declares none, and services: {} removes every service of the partial",
	)
	ErrInvalidName = errors.New(
		"must be 1 to 63 lowercase letters, digits and hyphens, starting with a letter and ending with a letter or digit",
	)
	ErrImageWithBuild         = errors.New("image cannot be combined with dockerfile or context")
	ErrPortRequired           = errors.New("needs port; a service without port is a worker and receives no traffic")
	ErrNoRegions              = errors.New("at least one region is required")
	ErrRegionIncomplete       = errors.New("cpu, memory, replicas.min and replicas.max are required")
	ErrAutoscalingTarget      = errors.New("autoscaling needs cpuTarget")
	ErrEnvironmentsInOverride = errors.New("environments cannot be nested inside an environment override")
	ErrNotAnObject            = errors.New("must be a mapping")
	ErrRestart                = fmt.Errorf("must be %s, %s or %s", RestartOnFailure, RestartAlways, RestartNever)
	ErrMaxRestarts            = fmt.Errorf("must be between %d and %d", MinRestarts, MaxRestarts)
	ErrMaxRestartsMode        = fmt.Errorf("applies only to restart: %s", RestartOnFailure)
	ErrDeployTimeout          = fmt.Errorf("must be between %d and %d seconds", MinDeployTimeout, MaxDeployTimeout)
	ErrTraceSampling          = fmt.Errorf("must be a percent between 0 and %d", MaxTraceSampling)
	ErrNameTaken              = errors.New("is also a service name; services and crons share one set of names")
	ErrScheduleRequired       = errors.New("schedule is required, such as \"0 3 * * *\" or @daily")
	ErrCronTimeout            = fmt.Errorf("must be between 1 and %d seconds", MaxCronTimeout)
	ErrCronRetries            = fmt.Errorf("must be between 0 and %d", MaxCronRetries)
	ErrCronRegionIncomplete   = errors.New("cpu and memory are required")
)

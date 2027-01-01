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
	ErrImageWithBuild         = errors.New("image cannot be combined with dockerfile, context or repo")
	ErrNeedsRepo              = errors.New("needs repo")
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
	ErrNameTaken              = errors.New(
		"is the name of more than one of them; services, jobs, buckets and volumes share one set of names",
	)
	ErrJobTimeout          = fmt.Errorf("must be between 1 and %d seconds", MaxJobTimeout)
	ErrJobRetries          = fmt.Errorf("must be between 0 and %d", MaxJobRetries)
	ErrJobRegionIncomplete = errors.New("cpu and memory are required")
	ErrBucketRegion        = errors.New("region is required; a bucket stores its objects in one region")
	ErrBucketExpiryRules   = fmt.Errorf("at most %d rules", MaxBucketExpiryRules)
	ErrBucketFolder        = errors.New(
		"must be a folder such as tmp/ or exports/2026/: names ending in /, without a leading /",
	)
	ErrBucketExpiryDays     = fmt.Errorf("must be between 1 and %d days", MaxBucketExpiryDays)
	ErrBucketFolderRepeated = errors.New("another rule covers the same folder")
	ErrBucketCORSRules      = fmt.Errorf("at most %d rules", MaxBucketCORSRules)
	ErrBucketOrigins        = fmt.Errorf("must list 1 to %d origins", MaxBucketOrigins)
	ErrBucketOrigin         = errors.New(
		"each must be scheme://host[:port] in lowercase, such as https://app.example.com, with no path and at most one *",
	)
	ErrBucketMethod          = errors.New("must be at most 5 methods, each GET, HEAD, PUT, POST or DELETE")
	ErrBucketHeaders         = fmt.Errorf("at most %d headers", MaxBucketHeaders)
	ErrBucketRequestHeader   = errors.New("each must be a header name such as content-type, or * for any")
	ErrBucketExposedHeader   = errors.New("each must be a header name such as ETag, without *")
	ErrBucketCORSAge         = fmt.Errorf("must be between 0 and %d seconds", MaxBucketCORSAge)
	ErrPreviewBaseRequired   = errors.New("base is required: the environment every preview copies")
	ErrPreviewBase           = errors.New("must name a standard environment, not preview")
	ErrPreviewTTL            = fmt.Errorf("must be between 1 and %d hours", MaxPreviewTTL)
	ErrPreviewSecret         = errors.New("must be a secret name, listed once")
	ErrPreviewSecretReserved = errors.New("names a bucket's key, which no preview copies")
)

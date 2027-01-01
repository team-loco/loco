package converter

import (
	"cmp"
	"errors"
	"fmt"
	"slices"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/imagepath"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/observabilityconfig"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

var (
	ErrRegionNotFound           = errors.New("region not found in resource spec")
	ErrRegionDisabled           = errors.New("region is not enabled")
	ErrRegionNotTargeted        = errors.New("the deployment sizes a region it does not target")
	errResourceSpecNotService   = errors.New("resourceSpec must contain a service spec")
	errDeploymentSpecNotService = errors.New("deployment spec must contain a service spec")
	errEmptySpecBytes           = errors.New("spec bytes cannot be empty")
)

// DeserializeResourceSpec deserializes a ResourceSpec from the JSON bytes stored in the database.
// Only services, jobs, buckets and volumes have a spec; any other type is an error.
//
//nolint:dupl // DeserializeDeploymentSpec reads the deployment messages of the same types.
func DeserializeResourceSpec(specBytes []byte, resourceType genDb.ResourceType) (*resourcev1.ResourceSpec, error) {
	switch resourceType {
	case genDb.ResourceTypeService:
		var service resourcev1.ServiceSpec
		if err := unmarshalInto(specBytes, &service); err != nil {
			return nil, err
		}
		return &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Service{Service: &service}}, nil
	case genDb.ResourceTypeJob:
		var job resourcev1.JobSpec
		if err := unmarshalInto(specBytes, &job); err != nil {
			return nil, err
		}
		return &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Job{Job: &job}}, nil
	case genDb.ResourceTypeBucket:
		var bucket deploymentv1.BucketSpec
		if err := unmarshalInto(specBytes, &bucket); err != nil {
			return nil, err
		}
		return &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Bucket{Bucket: &bucket}}, nil
	case genDb.ResourceTypeVolume:
		var volume deploymentv1.VolumeSpec
		if err := unmarshalInto(specBytes, &volume); err != nil {
			return nil, err
		}
		return &resourcev1.ResourceSpec{Spec: &resourcev1.ResourceSpec_Volume{Volume: &volume}}, nil
	default:
		return nil, fmt.Errorf("unsupported resource type: %s", resourceType)
	}
}

// DeserializeDeploymentSpec deserializes a DeploymentSpec from JSON bytes based on the resource type.
// The specBytes should contain only the inner deployment spec (ServiceDeploymentSpec, etc.), not the wrapper.
//
//nolint:dupl // DeserializeResourceSpec reads the resource messages of the same types.
func DeserializeDeploymentSpec(
	specBytes []byte,
	resourceType genDb.ResourceType,
) (*deploymentv1.DeploymentSpec, error) {
	switch resourceType {
	case genDb.ResourceTypeService:
		var service deploymentv1.ServiceDeploymentSpec
		if err := unmarshalInto(specBytes, &service); err != nil {
			return nil, err
		}
		return &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Service{Service: &service}}, nil
	case genDb.ResourceTypeJob:
		var job deploymentv1.JobDeploymentSpec
		if err := unmarshalInto(specBytes, &job); err != nil {
			return nil, err
		}
		return &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Job{Job: &job}}, nil
	case genDb.ResourceTypeBucket:
		var bucket deploymentv1.BucketSpec
		if err := unmarshalInto(specBytes, &bucket); err != nil {
			return nil, err
		}
		return &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Bucket{Bucket: &bucket}}, nil
	case genDb.ResourceTypeVolume:
		var volume deploymentv1.VolumeSpec
		if err := unmarshalInto(specBytes, &volume); err != nil {
			return nil, err
		}
		return &deploymentv1.DeploymentSpec{Spec: &deploymentv1.DeploymentSpec_Volume{Volume: &volume}}, nil
	default:
		return nil, fmt.Errorf("unsupported resource type: %s", resourceType)
	}
}

// unmarshalInto decodes the stored JSON of one spec message.
func unmarshalInto(specBytes []byte, spec proto.Message) error {
	if len(specBytes) == 0 {
		return errEmptySpecBytes
	}
	if err := protojson.Unmarshal(specBytes, spec); err != nil {
		return fmt.Errorf("failed to unmarshal %T: %w", spec, err)
	}
	return nil
}

// StoredDeploymentSpec combines the immutable configuration with its build and image columns.
func StoredDeploymentSpec(d genDb.Deployment, resourceType genDb.ResourceType) (*deploymentv1.DeploymentSpec, error) {
	spec, err := DeserializeDeploymentSpec(d.Spec, resourceType)
	if err != nil {
		return nil, err
	}
	var build *deploymentv1.BuildSource
	switch resourceType {
	case genDb.ResourceTypeService:
		build = spec.GetService().GetBuild()
	case genDb.ResourceTypeJob:
		build = spec.GetJob().GetBuild()
	}
	if build != nil {
		build.Image = imagepath.JoinImage(d.ImageRepository, d.ImageTag, d.ImageDigest)
		build.BuildId = nil
		if d.BuildID != nil {
			build.BuildId = new(d.BuildID.String())
		}
	}
	return spec, nil
}

// MergeDeploymentSpec merges a request DeploymentSpec with the resource's region targets and the
// API's configured defaults for every target region. The request takes precedence, then the
// region target, then the defaults. The merged spec sizes exactly the target regions.
func MergeDeploymentSpec(
	resourceSpec *resourcev1.ResourceSpec,
	requestSpec *deploymentv1.DeploymentSpec,
	regions []string,
	defaults servicedefaults.Defaults,
) (*deploymentv1.DeploymentSpec, error) {
	resourceServiceSpec := resourceSpec.GetService()
	if resourceServiceSpec == nil {
		return nil, errResourceSpecNotService
	}

	requestServiceSpec := requestSpec.GetService()
	if requestServiceSpec == nil {
		return nil, errDeploymentSpecNotService
	}

	for region := range requestServiceSpec.GetRegions() {
		if !slices.Contains(regions, region) {
			return nil, fmt.Errorf("%w: %s", ErrRegionNotTargeted, region)
		}
	}
	targets := make(map[string]*deploymentv1.RegionDeploymentTarget, len(regions))
	for _, region := range regions {
		regionTarget, ok := resourceServiceSpec.GetRegions()[region]
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrRegionNotFound, region)
		}
		if !regionTarget.GetEnabled() {
			return nil, fmt.Errorf("%w: %s", ErrRegionDisabled, region)
		}
		targets[region] = defaults.Fill(regionTarget, requestServiceSpec.GetRegions()[region]).Proto()
	}

	healthCheck := requestServiceSpec.GetHealthCheck()
	// A deployment without a port runs no health check.
	if healthCheck == nil && requestServiceSpec.Port != nil {
		healthCheck = resourceServiceSpec.GetHealthCheck()
	}
	observability := observabilityconfig.Resolve(
		resourceServiceSpec.GetObservability(),
		requestServiceSpec.GetObservability(),
	)
	routing := requestServiceSpec.GetRouting()
	if routing == nil {
		routing = &deploymentv1.ServiceRouting{
			PathPrefix:  resourceServiceSpec.GetRouting().GetPathPrefix(),
			IdleTimeout: resourceServiceSpec.GetRouting().GetIdleTimeout(),
		}
	}
	path, timeout := defaults.Routing(routing.GetPathPrefix(), routing.GetIdleTimeout())
	mergedServiceSpec := &deploymentv1.ServiceDeploymentSpec{
		Routing:       &deploymentv1.ServiceRouting{PathPrefix: path, IdleTimeout: timeout},
		Platform:      cmp.Or(requestServiceSpec.GetPlatform(), string(defaults.TargetPlatform)),
		Observability: observability.Proto(),
		Build:         requestServiceSpec.GetBuild(),
		Command:       requestServiceSpec.GetCommand(),
		Args:          requestServiceSpec.GetArgs(),
		Port:          requestServiceSpec.Port,
		Env:           requestServiceSpec.GetEnv(),
		Regions:       targets,
		HealthCheck:   healthCheck,
		Volume:        requestServiceSpec.GetVolume(),
	}

	return &deploymentv1.DeploymentSpec{
		Spec: &deploymentv1.DeploymentSpec_Service{Service: mergedServiceSpec},
	}, nil
}

// ProtoToServiceDeploymentSpec converts a proto DeploymentSpec to a controller ServiceDeploymentSpec
// This is the canonical conversion from proto (source of truth) to controller CRD types
func ProtoToServiceDeploymentSpec(spec *deploymentv1.DeploymentSpec) *locoControllerV1.ServiceDeploymentSpec {
	if spec == nil {
		return &locoControllerV1.ServiceDeploymentSpec{}
	}

	// extract ServiceDeploymentSpec from oneof
	serviceSpec := spec.GetService()
	if serviceSpec == nil {
		return &locoControllerV1.ServiceDeploymentSpec{}
	}

	var healthCheck *locoControllerV1.HealthCheckSpec
	if serviceSpec.GetHealthCheck() != nil {
		healthCheck = &locoControllerV1.HealthCheckSpec{
			Path:               serviceSpec.GetHealthCheck().GetPath(),
			StartupGracePeriod: serviceSpec.GetHealthCheck().GetInitialDelaySeconds(),
			Interval:           serviceSpec.GetHealthCheck().GetIntervalSeconds(),
			Timeout:            serviceSpec.GetHealthCheck().GetTimeoutSeconds(),
			FailThreshold:      serviceSpec.GetHealthCheck().GetFailureThreshold(),
		}
	}

	return &locoControllerV1.ServiceDeploymentSpec{
		Platform:      serviceSpec.GetPlatform(),
		Observability: controllerObservability(serviceSpec.GetObservability()),
		Image:         serviceSpec.GetBuild().GetImage(),
		Command:       serviceSpec.GetCommand(),
		Args:          serviceSpec.GetArgs(),
		Port:          serviceSpec.Port,
		HealthCheck:   healthCheck,
		Env:           serviceSpec.GetEnv(),
	}
}

func ProtoToRoutingSpec(
	routing *resourcev1.RoutingConfig,
	hostname string,
	defaults servicedefaults.Defaults,
) *locoControllerV1.RoutingSpec {
	if hostname == "" {
		return nil
	}

	pathPrefix, idleTimeout := defaults.Routing(routing.GetPathPrefix(), routing.GetIdleTimeout())
	return &locoControllerV1.RoutingSpec{
		HostName:    hostname,
		PathPrefix:  pathPrefix,
		IdleTimeout: idleTimeout,
	}
}

func ProtoToResourcesSpec(target *deploymentv1.RegionDeploymentTarget) *locoControllerV1.ResourcesSpec {
	scalers := target.GetScalers()
	return &locoControllerV1.ResourcesSpec{
		CPU:      target.GetCpu(),
		Memory:   target.GetMemory(),
		Replicas: locoControllerV1.ReplicasSpec{Min: target.GetMinReplicas(), Max: target.GetMaxReplicas()},
		Scalers: locoControllerV1.ScalersSpec{
			Enabled:   scalers.GetEnabled(),
			CPUTarget: scalers.GetCpuTarget(),
		},
	}
}

func controllerObservability(settings *deploymentv1.ObservabilityConfig) locoControllerV1.ObservabilityConfig {
	resolved := observabilityconfig.Resolve(nil, settings)
	return locoControllerV1.ObservabilityConfig{InjectOtel: resolved.InjectOtel, TraceSampling: resolved.TraceSampling}
}

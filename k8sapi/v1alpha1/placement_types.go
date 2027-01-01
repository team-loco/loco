package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ContainerResources is the CPU and memory a container requests and is limited to.
type ContainerResources struct {
	// +required
	// +kubebuilder:validation:MinLength=1
	CPU string `json:"cpu"`
	// +required
	// +kubebuilder:validation:MinLength=1
	Memory string `json:"memory"`
}

// ResourcesSpec contains CPU, Memory, replicas, and autoscaling
type ResourcesSpec struct {
	ContainerResources `json:",inline"`

	// +required
	Replicas ReplicasSpec `json:"replicas"`
	// +optional
	Scalers ScalersSpec `json:"scalers,omitzero"`
}

type ReplicasSpec struct {
	// +required
	// +kubebuilder:validation:Minimum=1
	Min int32 `json:"min"`
	// +required
	// +kubebuilder:validation:Minimum=1
	Max int32 `json:"max"`
}

type ScalersSpec struct {
	Enabled   bool  `json:"enabled,omitzero"`
	CPUTarget int32 `json:"cpuTarget,omitzero"`
}

// HealthCheckSpec describes readiness/liveness checks
type HealthCheckSpec struct {
	// +required
	// +kubebuilder:validation:MinLength=1
	Path string `json:"path"`
	// +required
	// +kubebuilder:validation:Minimum=1
	Interval int32 `json:"interval"` // seconds
	// +required
	// +kubebuilder:validation:Minimum=1
	Timeout int32 `json:"timeout"` // seconds
	// +required
	// +kubebuilder:validation:Minimum=1
	FailThreshold int32 `json:"failThreshold"`
	// +optional
	// +kubebuilder:validation:Minimum=0
	StartupGracePeriod int32 `json:"startupGracePeriod,omitzero"` // seconds
}

// RoutingSpec exposes the service on the gateway at HostName.
type RoutingSpec struct {
	// +required
	// +kubebuilder:validation:MinLength=1
	HostName string `json:"hostName"`
	// +required
	// +kubebuilder:validation:MinLength=1
	PathPrefix string `json:"pathPrefix"`
	// +required
	// +kubebuilder:validation:Minimum=1
	IdleTimeout int32 `json:"idleTimeout"` // seconds
}

// ResourceTypeService is the Type of a Placement that runs a long-lived service.
const ResourceTypeService = "SERVICE"

// PlacementSpec defines the desired state of Placement
// +kubebuilder:validation:XValidation:rule="self.type in ['BUCKET', 'VOLUME'] ? !has(self.disk) : has(self.disk)",message="a service or job needs a disk and every other type takes none"
type PlacementSpec struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="placementId is immutable"
	PlacementID string `json:"placementId"`
	// Type is the resource type: SERVICE, JOB, BUCKET or VOLUME.
	Type           string `json:"type"`
	ResourceID     string `json:"resourceId,omitempty"` // UUIDv7 as string
	Slug           string `json:"slug,omitempty"`
	OrganizationID string `json:"organizationId,omitempty"` // UUIDv7 as string
	WorkspaceID    string `json:"workspaceId,omitempty"`    // UUIDv7 as string
	// +kubebuilder:validation:MinLength=1
	Region string `json:"region"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="environmentId is immutable"
	EnvironmentID   string `json:"environmentId"`             // UUIDv7 as string
	EnvironmentName string `json:"environmentName,omitempty"` // e.g. "production", "staging"
	DeploymentID    string `json:"deploymentId,omitempty"`    // UUIDv7 as string
	// RestartedAt is when the resource was last restarted; a new value replaces its replicas.
	RestartedAt string `json:"restartedAt,omitempty"`
	// Disk is the local disk, writable layer and logs, each container of a service or job requests
	// and is evicted past. A bucket or volume has no container.
	// +optional
	// +kubebuilder:validation:MinLength=1
	Disk string `json:"disk,omitempty"`

	ServiceSpec *ServiceSpec `json:"serviceSpec,omitempty"`
	JobSpec     *JobSpec     `json:"jobSpec,omitempty"`
	BucketSpec  *BucketSpec  `json:"bucketSpec,omitempty"`
	VolumeSpec  *VolumeSpec  `json:"volumeSpec,omitempty"`
}

// HoldsData reports whether deleting the Placement deletes data nothing can rebuild. Such a Placement
// stays on its cluster while its organization is suspended, and goes only on an explicit delete.
func (spec *PlacementSpec) HoldsData() bool {
	return spec.Type == ResourceTypeBucket || spec.Type == ResourceTypeVolume
}

// Container returns the container of the spec Type names, or nil when that spec is missing.
func (spec *PlacementSpec) Container() *ContainerSpec {
	switch spec.Type {
	case ResourceTypeService:
		if spec.ServiceSpec == nil || spec.ServiceSpec.Deployment == nil {
			return nil
		}
		return &spec.ServiceSpec.Deployment.ContainerSpec
	case ResourceTypeJob:
		if spec.JobSpec == nil {
			return nil
		}
		return &spec.JobSpec.Container
	}
	return nil
}

// EnvSecretRef returns the env Secret reference of the spec Type names: the container's for a
// service or job, the bucket's for a bucket.
func (spec *PlacementSpec) EnvSecretRef() *EnvSecretRef {
	if field := spec.envSecretRefField(); field != nil {
		return *field
	}
	return nil
}

// SetEnvSecretRef sets the env Secret reference of the spec Type names and reports false when
// that spec is missing.
func (spec *PlacementSpec) SetEnvSecretRef(ref *EnvSecretRef) bool {
	field := spec.envSecretRefField()
	if field == nil {
		return false
	}
	*field = ref
	return true
}

func (spec *PlacementSpec) envSecretRefField() **EnvSecretRef {
	if spec.Type == ResourceTypeBucket {
		if spec.BucketSpec == nil {
			return nil
		}
		return &spec.BucketSpec.EnvSecretRef
	}
	if container := spec.Container(); container != nil {
		return &container.EnvSecretRef
	}
	return nil
}

// ServiceSpec contains service-specific deployment and resource configuration
type ServiceSpec struct {
	// Deployment info (current or requested)
	// +required
	Deployment *ServiceDeploymentSpec `json:"deployment"`

	// Resources (CPU, Memory, Replicas, Scalers)
	// +required
	Resources *ResourcesSpec `json:"resources"`

	// Routing exposes the service to the internet. Without it the service gets no HTTPRoute and no gateway ingress.
	Routing *RoutingSpec `json:"routing,omitempty"`

	// Volume is the volume the service mounts. A service with a volume runs one replica.
	// +optional
	Volume *VolumeMount `json:"volume,omitempty"`

	// +required
	RestartPolicy RestartPolicySpec `json:"restartPolicy"`

	// DeployTimeoutSeconds is how long a new placement revision has to become healthy before Loco stops it.
	// +required
	// +kubebuilder:validation:Minimum=60
	// +kubebuilder:validation:Maximum=3600
	DeployTimeoutSeconds int32 `json:"deployTimeoutSeconds"`
}

// +kubebuilder:validation:Enum=on-failure;always;never
type RestartMode string

const (
	RestartOnFailure RestartMode = "on-failure"
	RestartAlways    RestartMode = "always"
	RestartNever     RestartMode = "never"
)

// RestartPolicySpec decides when a replica's exits stop the revision. Under on-failure, the exit past
// MaxRestarts before the replica stays up for the controller's health window stops it; under never,
// the first exit; under always, none.
type RestartPolicySpec struct {
	// +required
	Mode RestartMode `json:"mode"`
	// MaxRestarts is the on-failure budget.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=5
	MaxRestarts int32 `json:"maxRestarts,omitzero"`
}

// ObservabilityConfig controls automatic application SDK environment configuration and trace sampling.
type ObservabilityConfig struct {
	// InjectOtel supplies SDK environment defaults for each variable the application does not set itself.
	// +optional
	// +kubebuilder:default=true
	InjectOtel bool `json:"injectOtel"`
	// TraceSampling is the percent of traces kept by the gateway and by the injected SDK sampler.
	// +optional
	// +kubebuilder:default=100
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	TraceSampling int32 `json:"traceSampling"`
}

// ContainerSpec is the container every resource type runs: its image, entrypoint and environment.
type ContainerSpec struct {
	// +kubebuilder:validation:Enum=linux/amd64;linux/arm64
	Platform string `json:"platform"`

	// +optional
	// +kubebuilder:default={}
	Observability ObservabilityConfig `json:"observability"`

	// +required
	// +kubebuilder:validation:MinLength=1
	Image string `json:"image"`

	// Command replaces the image ENTRYPOINT. Without it the image's ENTRYPOINT runs.
	// +optional
	// +kubebuilder:validation:MaxItems=100
	// +kubebuilder:validation:items:MinLength=1
	Command []string `json:"command,omitempty"`
	// Args replaces the image CMD. Without it the image's CMD is passed to the entrypoint.
	// +optional
	// +kubebuilder:validation:MaxItems=100
	Args []string `json:"args,omitempty"`

	Env          map[string]string `json:"env,omitempty"`
	EnvSecretRef *EnvSecretRef     `json:"envSecretRef,omitempty"`
}

// ServiceDeploymentSpec is a service's container and the port it listens on.
type ServiceDeploymentSpec struct {
	ContainerSpec `json:",inline"`

	// Port is the port the service listens on. Without it the service is a worker: it gets no
	// Service, no route and no readiness probe.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port *int32 `json:"port,omitempty"`

	HealthCheck *HealthCheckSpec `json:"healthCheck,omitempty"`
}

// EnvSecretRef names the agent's staged Secret that holds a placement's secret values and the
// placement revision whose values it must carry.
type EnvSecretRef struct {
	// +required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// +required
	// +kubebuilder:validation:Minimum=1
	Revision int64 `json:"revision"`
}

// PlacementStatus defines the observed state of Placement.
type PlacementStatus struct {
	ReadyReplicas int32 `json:"readyReplicas,omitzero"`

	Rollout *RolloutStatus `json:"rollout,omitempty"`

	ObservedPlacementRevision int64  `json:"observedPlacementRevision,omitzero"`
	ObservedDeploymentID      string `json:"observedDeploymentId,omitempty"`

	Job *JobStatus `json:"job,omitempty"`

	// Backups is set for a volume.
	Backups *VolumeBackupStatus `json:"backups,omitempty"`
	// VolumeSize is the size the volume's claim asks the cluster for, which the cluster does not take back.
	// It is 0 while the volume has no disk yet, and empty while that is unknown or the disk is lost.
	VolumeSize string `json:"volumeSize,omitempty"`

	// AppliedSpec digests the inputs and owned objects of the last completed spec reconcile of a service;
	// while it matches, a reconcile only refreshes status.
	AppliedSpec string `json:"appliedSpec,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:metadata:annotations="helm.sh/resource-policy=keep"

// Placement is the Schema for the placements API
type Placement struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of Placement
	// +required
	Spec PlacementSpec `json:"spec"`

	// status defines the observed state of Placement
	// +optional
	Status PlacementStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// PlacementList contains a list of Placement
type PlacementList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []Placement `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Placement{}, &PlacementList{})
}

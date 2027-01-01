package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	BuildPhasePending   = "Pending"
	BuildPhaseRunning   = "Running"
	BuildPhaseSucceeded = "Succeeded"
	BuildPhaseFailed    = "Failed"
	BuildPhaseCanceled  = "Canceled"

	BuildImageTagPrefix = "build-"
	BuildCacheTagPrefix = "buildcache-"
)

// +kubebuilder:validation:Enum=Fetch;Prepare;Build;Push
type BuildStage string

// Prepare runs only for a Railpack build, between Fetch and Build.
const (
	BuildStageFetch   BuildStage = "Fetch"
	BuildStagePrepare BuildStage = "Prepare"
	BuildStageBuild   BuildStage = "Build"
	BuildStagePush    BuildStage = "Push"
)

// BuildStages lists every stage in the order a build runs them.
var BuildStages = []BuildStage{BuildStageFetch, BuildStagePrepare, BuildStageBuild, BuildStagePush}

type BuildSpec struct {
	// +kubebuilder:validation:Enum=linux/amd64;linux/arm64
	Platform string `json:"platform"`

	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	BuildID string `json:"buildId"`

	// +optional
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	OrganizationID string `json:"organizationId,omitempty"`

	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	WorkspaceID string `json:"workspaceId"`

	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	ResourceID string `json:"resourceId"`

	// +kubebuilder:validation:MaxLength=4096
	// +kubebuilder:validation:Pattern=`^https?://`
	SourceURL string `json:"sourceURL"`

	// DockerfilePath is the Dockerfile relative to Context; empty builds with Railpack.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=1024
	// +kubebuilder:validation:XValidation:rule="!self.startsWith('/') && !self.endsWith('/') && !self.split('/').exists(p, p == '..' || p == '.' || p == '')",message="dockerfilePath must be a relative path inside the build context"
	DockerfilePath string `json:"dockerfilePath,omitempty"`

	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=1024
	// +kubebuilder:validation:XValidation:rule="self == '.' || (!self.startsWith('/') && !self.endsWith('/') && !self.split('/').exists(p, p == '..' || p == '.' || p == ''))",message="context must be '.' or a relative directory inside the uploaded source"
	Context string `json:"context"`

	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?(:[0-9]+)?(/[a-z0-9]+([._-][a-z0-9]+)*)+$`
	ImageRepository string `json:"imageRepository"`

	// +optional
	// +kubebuilder:validation:MaxLength=330
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?(:[0-9]+)?(/[a-z0-9]+([._-][a-z0-9]+)*)+@sha256:[a-f0-9]{64}$`
	CacheRef string `json:"cacheRef,omitempty"`
}

// ImageVolumes are the folders an image declares with VOLUME.
type ImageVolumes struct {
	// +optional
	Paths []string `json:"paths,omitempty"`
}

type BuildStatus struct {
	// +optional
	// +kubebuilder:validation:Enum=Pending;Running;Succeeded;Failed;Canceled
	Phase string `json:"phase,omitempty"`

	// +optional
	Stage BuildStage `json:"stage,omitempty"`

	// +optional
	StageSince *metav1.Time `json:"stageSince,omitempty"`

	// +optional
	ImageDigest string `json:"imageDigest,omitempty"`

	// +optional
	CacheDigest string `json:"cacheDigest,omitempty"`

	// StartCommand is the shell line a Railpack image runs by default; empty when Railpack detected none.
	// +optional
	// +kubebuilder:validation:MaxLength=4096
	StartCommand *string `json:"startCommand,omitempty"`

	// ImageVolumes are the folders the image declares with VOLUME; nil when the builder did not report them.
	// +optional
	ImageVolumes *ImageVolumes `json:"imageVolumes,omitempty"`

	// +optional
	Message string `json:"message,omitempty"`

	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`

	// +optional
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:metadata:annotations="helm.sh/resource-policy=keep"
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Image",type=string,JSONPath=`.status.imageDigest`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="self.metadata.name.size() <= 63",message="metadata.name must be at most 63 characters"
type Build struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec is immutable"
	Spec BuildSpec `json:"spec"`

	// +optional
	Status BuildStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true
type BuildList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []Build `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Build{}, &BuildList{})
}

func (b *Build) Finished() bool {
	switch b.Status.Phase {
	case BuildPhaseSucceeded:
		return true
	case BuildPhaseFailed:
		return true
	case BuildPhaseCanceled:
		return true
	default:
		return false
	}
}

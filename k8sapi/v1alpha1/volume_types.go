package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// ResourceTypeVolume is the Type of a Placement that holds one disk.
const ResourceTypeVolume = "VOLUME"

// FinalizerVolumeBackups holds a volume Placement until nothing of a running copy is left on the cluster.
const FinalizerVolumeBackups = "loco.io/volume-backups"

// VolumeSpec is one disk that outlives the service or job that mounts it.
type VolumeSpec struct {
	// Size is the disk's size as a Kubernetes quantity. It only grows.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=32
	// +kubebuilder:validation:XValidation:rule="quantity(self).compareTo(quantity(oldSelf)) >= 0",message="a volume's size can only grow"
	Size string `json:"size"`
}

// VolumeMount mounts a volume of the same environment into a service's or job's container.
type VolumeMount struct {
	// VolumeID is the resource ID of the volume; VolumeClaimName derives its claim from it.
	// +required
	// +kubebuilder:validation:MinLength=1
	VolumeID string `json:"volumeId"`

	// Path is the absolute path the container sees the volume at.
	// +required
	// +kubebuilder:validation:MinLength=2
	// +kubebuilder:validation:MaxLength=1024
	// +kubebuilder:validation:Pattern=`^/[^:]+$`
	Path string `json:"path"`

	// User is the numeric user and group the container runs as and that owns the volume's files.
	// Without it the container runs as the image's user.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	User *int64 `json:"user,omitempty"`
}

// VolumeMount returns the volume the service or job mounts, nil without one.
func (spec *PlacementSpec) VolumeMount() *VolumeMount {
	switch {
	case spec.Type == ResourceTypeService && spec.ServiceSpec != nil:
		return spec.ServiceSpec.Volume
	case spec.Type == ResourceTypeJob && spec.JobSpec != nil:
		return spec.JobSpec.Volume
	default:
		return nil
	}
}

// VolumeBackupStatus is the copies of a volume in the region's backup storage and the copy being made.
type VolumeBackupStatus struct {
	// Copies are the copies that can be restored, oldest first.
	// +optional
	// +kubebuilder:validation:MaxItems=7
	Copies []VolumeCopy `json:"copies,omitempty"`

	// Failure is the last failure since the newest copy.
	// +optional
	Failure *VolumeBackupFailure `json:"failure,omitempty"`

	// Running is the copy being made or cleaned up after.
	// +optional
	Running *RunningVolumeCopy `json:"running,omitempty"`
}

// VolumeCopy is one copy of a volume.
type VolumeCopy struct {
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	ID string `json:"id"`
	// +required
	Time metav1.Time `json:"time"`
	// SizeBytes is the size of the files in the copy.
	// +required
	// +kubebuilder:validation:Minimum=0
	SizeBytes int64 `json:"sizeBytes"`
}

// VolumeBackupFailure is why the last copy failed, in words for the volume's owner.
type VolumeBackupFailure struct {
	// +required
	Time metav1.Time `json:"time"`
	// +required
	// +kubebuilder:validation:MaxLength=1024
	Reason string `json:"reason"`
	// RetryAt is the earliest time of the next copy.
	// +required
	RetryAt metav1.Time `json:"retryAt"`
}

// VolumeCopyPhase is how far a running copy is: Snapshot, Upload, Cleanup, and then Prune and a second Cleanup when
// it has old copies to remove. The disk can have a snapshot in Snapshot and Cleanup, and does not grow meanwhile.
// +kubebuilder:validation:Enum=Snapshot;Upload;Cleanup;Prune
type VolumeCopyPhase string

const (
	// VolumeCopySnapshot freezes the disk's content and makes a temporary disk from it.
	VolumeCopySnapshot VolumeCopyPhase = "Snapshot"
	// VolumeCopyUpload sends the temporary disk's files to the backup storage.
	VolumeCopyUpload VolumeCopyPhase = "Upload"
	// VolumeCopyCleanup removes what the copy left on the cluster, after its result is recorded.
	VolumeCopyCleanup VolumeCopyPhase = "Cleanup"
	// VolumeCopyPrune removes old copies from the backup storage.
	VolumeCopyPrune VolumeCopyPhase = "Prune"
)

// RunningVolumeCopy is a copy between its start and the removal of everything it made on the cluster.
type RunningVolumeCopy struct {
	// +required
	Phase VolumeCopyPhase `json:"phase"`
	// PhaseAt is when the phase began.
	// +required
	PhaseAt metav1.Time `json:"phaseAt"`
	// +required
	StartedAt metav1.Time `json:"startedAt"`
	// Node is the one node that reaches the volume's disk, empty when several do and once the copy is off the node.
	// +optional
	Node string `json:"node,omitempty"`
	// Remove is the IDs of the old copies in the backup storage that Prune removes. None of them is in Copies.
	// +optional
	// +kubebuilder:validation:MaxItems=20
	Remove []string `json:"remove,omitempty"`
}

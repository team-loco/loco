package v1alpha1

// ResourceTypeVolume is the Type of a Placement that holds one disk.
const ResourceTypeVolume = "VOLUME"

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

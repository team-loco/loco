package v1alpha1

// ResourceTypeBucket is the Type of a Placement that serves one S3 bucket.
const ResourceTypeBucket = "BUCKET"

// BucketSpec is one S3 bucket served from its own volume at HostName, path-style. The
// application keys arrive in the env Secret EnvSecretRef names.
type BucketSpec struct {
	// BucketName is the bucket's name in S3 requests.
	// +required
	// +kubebuilder:validation:MinLength=3
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9-]*[a-z0-9]$`
	BucketName string `json:"bucketName"`

	// VolumeSize is the size of the volume that holds the objects.
	// +required
	// +kubebuilder:validation:MinLength=1
	VolumeSize string `json:"volumeSize"`

	// HostName is the public hostname the bucket's S3 endpoint is served at.
	// +required
	// +kubebuilder:validation:MinLength=1
	HostName string `json:"hostName"`

	// ExpiryRules delete objects a number of days after they were written. Where rules overlap,
	// the one with fewer days wins.
	// +optional
	// +kubebuilder:validation:MaxItems=100
	// +listType=map
	// +listMapKey=prefix
	ExpiryRules []BucketExpiryRule `json:"expiryRules,omitempty"`

	EnvSecretRef *EnvSecretRef `json:"envSecretRef,omitempty"`
}

// BucketExpiryRule deletes the objects under Prefix Days after they were written.
type BucketExpiryRule struct {
	// Prefix is a folder such as "tmp/" or "exports/2026/"; empty covers every object.
	// +required
	// +kubebuilder:validation:MaxLength=1024
	// +kubebuilder:validation:Pattern=`^([^/]+/)*$`
	Prefix string `json:"prefix"`

	// +required
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=9999
	Days int32 `json:"days"`
}

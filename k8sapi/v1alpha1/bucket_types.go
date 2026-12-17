package v1alpha1

const (
	// ResourceTypeBucket is the Type of a Placement that serves one S3 bucket.
	ResourceTypeBucket = "BUCKET"
	// FinalizerBucketCleanup holds a bucket Placement until the controller removes its pool state.
	FinalizerBucketCleanup = "loco.io/bucket-cleanup"
)

// BucketSpec is one S3 bucket in the cluster's shared object store, with its own user whose
// keys arrive in the env Secret EnvSecretRef names.
type BucketSpec struct {
	// BucketName is the bucket's name in S3 requests and the first label of its virtual-hosted
	// hostname: 3 to 63 lowercase letters, digits and hyphens, starting and ending with a letter
	// or digit. A dot would put the hostname outside the wildcard certificate.
	// +required
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="bucketName is immutable"
	BucketName string `json:"bucketName"`

	// QuotaBytes is the most bytes the bucket may store. The controller pauses the bucket's writes once
	// a size check finds it at or over this. Unset, the bucket has no limit of its own.
	// +optional
	// +kubebuilder:validation:Minimum=1
	QuotaBytes int64 `json:"quotaBytes,omitempty"`

	// OrgStorageFull pauses the bucket's writes: every bucket of its organization together stores the
	// organization's bucket storage limit or more.
	// +optional
	OrgStorageFull bool `json:"orgStorageFull,omitempty"`

	// ExpiryRules delete objects a number of days after they were written. Where rules overlap,
	// the one with fewer days wins.
	// +optional
	// +kubebuilder:validation:MaxItems=100
	// +listType=map
	// +listMapKey=prefix
	ExpiryRules []BucketExpiryRule `json:"expiryRules,omitempty"`

	// EnvSecretRef names the staged Secret that holds the bucket user's keys.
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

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

	// OrgStorageFull pauses the bucket's writes: every bucket of its organization together stores the
	// organization's bucket storage limit or more. Reads, lists and deletes still work.
	// +optional
	OrgStorageFull bool `json:"orgStorageFull,omitempty"`

	// OrgSuspended pauses the bucket's writes and its expiry rules while its organization is suspended.
	// Reads, lists and deletes still work.
	// +optional
	OrgSuspended bool `json:"orgSuspended,omitempty"`

	// ExpiryRules delete objects a number of days after they were written. Where rules overlap,
	// the one with fewer days wins.
	// +optional
	// +kubebuilder:validation:MaxItems=100
	// +listType=map
	// +listMapKey=prefix
	ExpiryRules []BucketExpiryRule `json:"expiryRules,omitempty"`

	// CORSRules let websites use the bucket from the browser; the first rule that matches a request answers it.
	// +optional
	// +kubebuilder:validation:MaxItems=10
	// +listType=atomic
	CORSRules []BucketCORSRule `json:"corsRules,omitempty"`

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

// BucketCORSRule lets pages of Origins send requests to the bucket and read its answers.
type BucketCORSRule struct {
	// Origins are each scheme://host[:port] with at most one "*", or "*" for every website.
	// +required
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=20
	// +kubebuilder:validation:items:MaxLength=255
	// +kubebuilder:validation:items:Pattern=`^([*]|[a-z][a-z0-9+.-]*://([a-z0-9._-]+(:([0-9]{1,5}|[*]))?|[a-z0-9._-]*[*][a-z0-9._-]*(:[0-9]{1,5})?))$`
	// +listType=atomic
	Origins []string `json:"origins"`

	// +required
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=5
	// +kubebuilder:validation:items:Enum=GET;HEAD;PUT;POST;DELETE
	// +listType=atomic
	Methods []string `json:"methods"`

	// RequestHeaders are header names, or "*" for any.
	// +optional
	// +kubebuilder:validation:MaxItems=20
	// +kubebuilder:validation:items:MaxLength=100
	// +kubebuilder:validation:items:Pattern=`^([*]|[A-Za-z0-9._-]+)$`
	// +listType=atomic
	RequestHeaders []string `json:"requestHeaders,omitempty"`

	// +optional
	// +kubebuilder:validation:MaxItems=20
	// +kubebuilder:validation:items:MaxLength=100
	// +kubebuilder:validation:items:Pattern=`^[A-Za-z0-9._-]+$`
	// +listType=atomic
	ExposedHeaders []string `json:"exposedHeaders,omitempty"`

	// MaxAgeSeconds is how long a browser may reuse the answer to a preflight request.
	// +required
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=86400
	MaxAgeSeconds int32 `json:"maxAgeSeconds"`
}

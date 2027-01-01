package locofile

const (
	Version           = 1
	FileName          = "loco.yaml"
	DefaultDockerfile = "Dockerfile"
	DefaultContext    = "."
)

// File is the root of a loco.yaml file.
type File struct {
	Version  int                `json:"version"`
	Partial  string             `json:"partial"`
	Services map[string]Service `json:"services,omitempty"`
	Jobs     map[string]Job     `json:"jobs,omitempty"`
	Buckets  map[string]Bucket  `json:"buckets,omitempty"`
	Volumes  map[string]Volume  `json:"volumes,omitempty"`
	Previews *Previews          `json:"previews,omitempty"`

	raw map[string]any
}

// BucketSecretPrefix starts the name of every secret that holds a bucket's key. Such secrets
// belong to their environment's buckets: no request sets them and no preview copies them.
const BucketSecretPrefix = "LOCO_BUCKET_"

// PreviewEnvironment is the override key every preview environment resolves, in place of its
// own slug.
const PreviewEnvironment = "preview"

// Previews configures the preview environments made from the file: the environment each one
// copies, how long it lives and the secrets it copies from that environment.
type Previews struct {
	Base     string   `json:"base"`
	TTLHours *int32   `json:"ttlHours,omitempty"`
	Secrets  []string `json:"secrets,omitempty"`
}

// Service is one deployable unit of the workspace.
type Service struct {
	Observability *Observability      `json:"observability,omitempty"`
	Dockerfile    string              `json:"dockerfile,omitempty"`
	Context       string              `json:"context,omitempty"`
	Repo          string              `json:"repo,omitempty"`
	Branch        string              `json:"branch,omitempty"`
	AutoDeploy    *bool               `json:"autoDeploy,omitempty"`
	Image         string              `json:"image,omitempty"`
	Command       []string            `json:"command,omitempty"`
	Args          []string            `json:"args,omitempty"`
	Port          *int32              `json:"port,omitempty"`
	Health        *Health             `json:"health,omitempty"`
	Routing       *Routing            `json:"routing,omitempty"`
	Domains       []string            `json:"domains,omitempty"`
	Env           map[string]string   `json:"env,omitempty"`
	Regions       map[string]Region   `json:"regions,omitempty"`
	Deploy        *Deploy             `json:"deploy,omitempty"`
	Volume        *VolumeMount        `json:"volume,omitempty"`
	Environments  map[string]Override `json:"environments,omitempty"`
}

// Override is the part of a service that one environment changes.
type Override struct {
	Observability *Observability    `json:"observability,omitempty"`
	Enabled       *bool             `json:"enabled,omitempty"`
	Dockerfile    string            `json:"dockerfile,omitempty"`
	Context       string            `json:"context,omitempty"`
	Repo          string            `json:"repo,omitempty"`
	Branch        string            `json:"branch,omitempty"`
	AutoDeploy    *bool             `json:"autoDeploy,omitempty"`
	Image         string            `json:"image,omitempty"`
	Command       []string          `json:"command,omitempty"`
	Args          []string          `json:"args,omitempty"`
	Port          *int32            `json:"port,omitempty"`
	Health        *Health           `json:"health,omitempty"`
	Routing       *Routing          `json:"routing,omitempty"`
	Domains       []string          `json:"domains,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	Regions       map[string]Region `json:"regions,omitempty"`
	Volume        *VolumeMount      `json:"volume,omitempty"`
}

// Observability controls automatic application SDK environment configuration.
type Observability struct {
	InjectOtel *bool `json:"injectOtel,omitempty"`
	// TraceSampling is the percent of traces kept, from 0 to 100.
	TraceSampling *int32 `json:"traceSampling,omitempty"`
}

// Health is the service health check.
type Health struct {
	Path               string `json:"path,omitempty"`
	Interval           *int32 `json:"interval,omitempty"`
	Timeout            *int32 `json:"timeout,omitempty"`
	FailThreshold      *int32 `json:"failThreshold,omitempty"`
	StartupGracePeriod *int32 `json:"startupGracePeriod,omitempty"`
}

// Deploy is the service's failure policy. Restart is on-failure, always or never; under on-failure
// the exit past MaxRestarts stops the version. A new version that is not healthy Timeout seconds
// after it starts rolling out stops too.
type Deploy struct {
	Restart     string `json:"restart,omitempty"`
	MaxRestarts *int32 `json:"maxRestarts,omitempty"`
	Timeout     *int32 `json:"timeout,omitempty"`
}

// Routing is the service HTTP routing.
type Routing struct {
	PathPrefix  string `json:"pathPrefix,omitempty"`
	IdleTimeout *int32 `json:"idleTimeout,omitempty"`
}

// Region is the service placement in one region.
type Region struct {
	CPU         string       `json:"cpu,omitempty"`
	Memory      string       `json:"memory,omitempty"`
	Replicas    *Replicas    `json:"replicas,omitempty"`
	Autoscaling *Autoscaling `json:"autoscaling,omitempty"`
}

// Replicas bounds the replica count.
type Replicas struct {
	Min *int32 `json:"min,omitempty"`
	Max *int32 `json:"max,omitempty"`
}

// Autoscaling holds the average CPU utilization percent to scale on.
type Autoscaling struct {
	CPUTarget *int32 `json:"cpuTarget"`
}

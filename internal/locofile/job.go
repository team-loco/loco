package locofile

// Job bounds; proto JobSpec holds the same, update both together.
const (
	MaxJobRetries = 5
	MaxJobTimeout = 86400
)

// Job runs to completion on request or on an optional schedule. Each region runs the schedule on its own, so a
// job in two regions runs twice per scheduled time.
type Job struct {
	Observability *Observability         `json:"observability,omitempty"`
	Dockerfile    string                 `json:"dockerfile,omitempty"`
	Context       string                 `json:"context,omitempty"`
	Repo          string                 `json:"repo,omitempty"`
	Branch        string                 `json:"branch,omitempty"`
	AutoDeploy    *bool                  `json:"autoDeploy,omitempty"`
	Image         string                 `json:"image,omitempty"`
	Command       []string               `json:"command,omitempty"`
	Args          []string               `json:"args,omitempty"`
	Schedule      string                 `json:"schedule,omitempty"`
	Timezone      string                 `json:"timezone,omitempty"`
	Timeout       *int32                 `json:"timeout,omitempty"`
	Retries       *int32                 `json:"retries,omitempty"`
	Paused        bool                   `json:"paused,omitempty"`
	Env           map[string]string      `json:"env,omitempty"`
	Regions       map[string]JobRegion   `json:"regions,omitempty"`
	Volume        *VolumeMount           `json:"volume,omitempty"`
	Environments  map[string]JobOverride `json:"environments,omitempty"`
}

// Manual reports whether runs start only on request.
func (job Job) Manual() bool {
	return job.Schedule == ""
}

// JobOverride is the part of a job that one environment changes.
type JobOverride struct {
	Observability *Observability       `json:"observability,omitempty"`
	Enabled       *bool                `json:"enabled,omitempty"`
	Dockerfile    string               `json:"dockerfile,omitempty"`
	Context       string               `json:"context,omitempty"`
	Repo          string               `json:"repo,omitempty"`
	Branch        string               `json:"branch,omitempty"`
	AutoDeploy    *bool                `json:"autoDeploy,omitempty"`
	Image         string               `json:"image,omitempty"`
	Command       []string             `json:"command,omitempty"`
	Args          []string             `json:"args,omitempty"`
	Schedule      string               `json:"schedule,omitempty"`
	Timezone      string               `json:"timezone,omitempty"`
	Timeout       *int32               `json:"timeout,omitempty"`
	Retries       *int32               `json:"retries,omitempty"`
	Paused        *bool                `json:"paused,omitempty"`
	Env           map[string]string    `json:"env,omitempty"`
	Regions       map[string]JobRegion `json:"regions,omitempty"`
	Volume        *VolumeMount         `json:"volume,omitempty"`
}

// JobRegion is the size of one run in a region.
type JobRegion struct {
	CPU    string `json:"cpu,omitempty"`
	Memory string `json:"memory,omitempty"`
}

// ResolveJobs returns every job as it applies to env, like Resolve does for services.
func ResolveJobs(file *File, env string) (map[string]Job, error) {
	jobs, err := resolve(file, env, keyJobs, validateJob)
	for name, job := range jobs {
		job.Volume = job.Volume.named(name)
		jobs[name] = job
	}
	return jobs, err
}

func validateJob(path string, job Job) []error {
	errs := validateObservability(path, job.Observability)
	errs = append(errs, validateMount(path, job.Volume)...)
	errs = append(errs, validateSource(path, source{
		image: job.Image, dockerfile: job.Dockerfile, context: job.Context, repo: job.Repo, branch: job.Branch,
		autoDeploy: job.AutoDeploy,
	})...)
	if outOfRange(job.Timeout, 1, MaxJobTimeout) {
		errs = append(errs, &FieldError{Path: path + ".timeout", Err: ErrJobTimeout})
	}
	if outOfRange(job.Retries, 0, MaxJobRetries) {
		errs = append(errs, &FieldError{Path: path + ".retries", Err: ErrJobRetries})
	}
	if len(job.Regions) == 0 {
		errs = append(errs, &FieldError{Path: path + ".regions", Err: ErrNoRegions})
	}
	for _, name := range sortedKeys(job.Regions) {
		region := job.Regions[name]
		if region.CPU == "" || region.Memory == "" {
			errs = append(errs, &FieldError{Path: path + ".regions." + name, Err: ErrJobRegionIncomplete})
		}
	}
	return errs
}

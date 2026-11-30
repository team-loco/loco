package locofile

import "slices"

// Cron bounds; proto CronSpec holds the same, update both together.
const (
	MaxCronRetries = 5
	MaxCronTimeout = 86400
)

// Cron is a job the workspace runs on a schedule. Each region runs the schedule on its own, so a
// job in two regions runs twice per scheduled time.
type Cron struct {
	Observability *Observability          `json:"observability,omitempty"`
	Dockerfile    string                  `json:"dockerfile,omitempty"`
	Context       string                  `json:"context,omitempty"`
	Image         string                  `json:"image,omitempty"`
	Command       []string                `json:"command,omitempty"`
	Args          []string                `json:"args,omitempty"`
	Schedule      string                  `json:"schedule"`
	Timezone      string                  `json:"timezone,omitempty"`
	Timeout       *int32                  `json:"timeout,omitempty"`
	Retries       *int32                  `json:"retries,omitempty"`
	Paused        bool                    `json:"paused,omitempty"`
	Env           map[string]string       `json:"env,omitempty"`
	Regions       map[string]CronRegion   `json:"regions,omitempty"`
	Environments  map[string]CronOverride `json:"environments,omitempty"`
}

// CronOverride is the part of a cron job that one environment changes.
type CronOverride struct {
	Observability *Observability        `json:"observability,omitempty"`
	Enabled       *bool                 `json:"enabled,omitempty"`
	Dockerfile    string                `json:"dockerfile,omitempty"`
	Context       string                `json:"context,omitempty"`
	Image         string                `json:"image,omitempty"`
	Command       []string              `json:"command,omitempty"`
	Args          []string              `json:"args,omitempty"`
	Schedule      string                `json:"schedule,omitempty"`
	Timezone      string                `json:"timezone,omitempty"`
	Timeout       *int32                `json:"timeout,omitempty"`
	Retries       *int32                `json:"retries,omitempty"`
	Paused        *bool                 `json:"paused,omitempty"`
	Env           map[string]string     `json:"env,omitempty"`
	Regions       map[string]CronRegion `json:"regions,omitempty"`
}

// CronRegion is the size of one run in a region.
type CronRegion struct {
	CPU    string `json:"cpu,omitempty"`
	Memory string `json:"memory,omitempty"`
}

// ResolveCrons returns every cron job as it applies to env, like Resolve does for services.
func ResolveCrons(file *File, env string) (map[string]Cron, error) {
	return resolve(file, env, keyCrons, validateCron)
}

// DisabledCrons returns, sorted, the names of the cron jobs the file disables for env.
func DisabledCrons(file *File, env string) []string {
	var names []string
	for name, cron := range file.Crons {
		override, hasOverride := cron.Environments[env]
		if hasOverride && override.Enabled != nil && !*override.Enabled {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func validateCron(path string, cron Cron) []error {
	var errs []error
	if cron.Image != "" && (cron.Dockerfile != "" || cron.Context != "") {
		errs = append(errs, &FieldError{Path: path, Err: ErrImageWithBuild})
	}
	if cron.Schedule == "" {
		errs = append(errs, &FieldError{Path: path + ".schedule", Err: ErrScheduleRequired})
	}
	if cron.Timeout != nil && (*cron.Timeout < 1 || *cron.Timeout > MaxCronTimeout) {
		errs = append(errs, &FieldError{Path: path + ".timeout", Err: ErrCronTimeout})
	}
	if cron.Retries != nil && (*cron.Retries < 0 || *cron.Retries > MaxCronRetries) {
		errs = append(errs, &FieldError{Path: path + ".retries", Err: ErrCronRetries})
	}
	if len(cron.Regions) == 0 {
		errs = append(errs, &FieldError{Path: path + ".regions", Err: ErrNoRegions})
	}
	for _, name := range sortedKeys(cron.Regions) {
		region := cron.Regions[name]
		if region.CPU == "" || region.Memory == "" {
			errs = append(errs, &FieldError{Path: path + ".regions." + name, Err: ErrCronRegionIncomplete})
		}
	}
	return errs
}

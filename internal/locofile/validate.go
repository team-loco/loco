package locofile

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const (
	MaxServiceNameLength = 63

	// Failure policy modes and bounds; k8sapi RestartPolicySpec holds the same, update both together.
	RestartOnFailure = "on-failure"
	RestartAlways    = "always"
	RestartNever     = "never"
	MinRestarts      = 1
	MaxRestarts      = 5
	MinDeployTimeout = 60
	MaxDeployTimeout = 3600
	MaxTraceSampling = 100
	MaxPreviewTTL    = 720
)

var (
	dnsLabelPattern = regexp.MustCompile(`^[a-z]([-a-z0-9]*[a-z0-9])?$`)
	// secretNamePattern is the name SecretService accepts.
	secretNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// validate checks the file's structure: required keys, name shapes and the merged service for
// every environment the file names. Limits on resources belong to the API.
func validate(file *File) error {
	var errs []error
	if file.Version != Version {
		errs = append(errs, &FieldError{Path: keyVersion, Err: ErrUnsupportedVersion})
	}
	switch {
	case file.Partial == "":
		errs = append(errs, &FieldError{Path: keyPartial, Err: ErrPartialRequired})
	case !IsDNSLabel(file.Partial):
		errs = append(errs, &FieldError{Path: keyPartial, Err: ErrInvalidName})
	}
	sections := []bool{file.Services != nil, file.Jobs != nil, file.Buckets != nil, file.Volumes != nil}
	if !slices.Contains(sections, true) {
		path := keyServices + ", " + keyJobs + ", " + keyBuckets + " or " + keyVolumes
		errs = append(errs, &FieldError{Path: path, Err: ErrNothingDeclared})
	}

	for _, name := range sortedKeys(file.Services) {
		service := file.Services[name]
		if !IsDNSLabel(name) {
			errs = append(errs, &FieldError{Path: servicePath(name), Err: ErrInvalidName})
		}
		errs = append(errs, validateService(servicePath(name), service)...)
		for _, env := range sortedKeys(service.Environments) {
			override := service.Environments[env]
			errs = append(errs, validateOverride(servicePath(name, keyEnvironments, env), override)...)
		}
	}
	for _, name := range sortedKeys(file.Jobs) {
		job := file.Jobs[name]
		path := entryPath(keyJobs, name)
		if !IsDNSLabel(name) {
			errs = append(errs, &FieldError{Path: path, Err: ErrInvalidName})
		}
		errs = append(errs, validateJob(path, job)...)
	}
	for _, name := range sortedKeys(file.Buckets) {
		path := entryPath(keyBuckets, name)
		if !IsDNSLabel(name) {
			errs = append(errs, &FieldError{Path: path, Err: ErrInvalidName})
		}
		errs = append(errs, validateBucket(path, file.Buckets[name])...)
	}
	for _, name := range sortedKeys(file.Volumes) {
		path := entryPath(keyVolumes, name)
		if !IsDNSLabel(name) {
			errs = append(errs, &FieldError{Path: path, Err: ErrInvalidName})
		}
		errs = append(errs, validateVolume(path, file.Volumes[name])...)
	}
	errs = append(errs, validateNames(file)...)
	if _, err := definedVolumes(file, ""); err != nil {
		errs = append(errs, err)
	}
	errs = append(errs, validateMounts(file.Services, file.Jobs, file.Volumes, "")...)
	errs = append(errs, validatePreviews(file.Previews)...)
	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	for _, env := range EnvironmentNames(file) {
		services, servicesErr := Resolve(file, env)
		jobs, jobsErr := ResolveJobs(file, env)
		volumes, volumesErr := resolve(file, env, keyVolumes, validateVolume)
		_, definedErr := definedVolumes(file, env)
		if err := errors.Join(servicesErr, jobsErr, volumesErr, definedErr); err != nil {
			errs = append(errs, err)
		} else {
			errs = append(errs, validateMounts(services, jobs, volumes, " (environment "+env+")")...)
		}
		if _, err := ResolveBuckets(file, env); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// validateNames refuses a name that two sections declare, on the later one.
func validateNames(file *File) []error {
	var errs []error
	taken := map[string]bool{}
	for _, section := range []struct {
		key   string
		names []string
	}{
		{keyServices, sortedKeys(file.Services)},
		{keyJobs, sortedKeys(file.Jobs)},
		{keyBuckets, sortedKeys(file.Buckets)},
		{keyVolumes, sortedKeys(file.Volumes)},
	} {
		for _, name := range section.names {
			if taken[name] {
				errs = append(errs, &FieldError{Path: entryPath(section.key, name), Err: ErrNameTaken})
			}
			taken[name] = true
		}
	}
	return errs
}

func validatePreviews(previews *Previews) []error {
	if previews == nil {
		return nil
	}
	var errs []error
	switch {
	case previews.Base == "":
		errs = append(errs, &FieldError{Path: keyPreviews + ".base", Err: ErrPreviewBaseRequired})
	case !IsDNSLabel(previews.Base):
		errs = append(errs, &FieldError{Path: keyPreviews + ".base", Err: ErrInvalidName})
	case previews.Base == PreviewEnvironment:
		errs = append(errs, &FieldError{Path: keyPreviews + ".base", Err: ErrPreviewBase})
	}
	if outOfRange(previews.TTLHours, 1, MaxPreviewTTL) {
		errs = append(errs, &FieldError{Path: keyPreviews + ".ttlHours", Err: ErrPreviewTTL})
	}
	for i, name := range previews.Secrets {
		path := fmt.Sprintf("%s.secrets[%d]", keyPreviews, i)
		switch {
		case !secretNamePattern.MatchString(name) || slices.Contains(previews.Secrets[:i], name):
			errs = append(errs, &FieldError{Path: path, Err: ErrPreviewSecret})
		case strings.HasPrefix(name, BucketSecretPrefix):
			errs = append(errs, &FieldError{Path: path, Err: ErrPreviewSecretReserved})
		}
	}
	return errs
}

func validateService(path string, service Service) []error {
	errs := validateDeploy(path, service.Deploy)
	errs = append(errs, validateObservability(path, service.Observability)...)
	errs = append(errs, validateSource(path, source{
		image: service.Image, dockerfile: service.Dockerfile, context: service.Context,
		repo: service.Repo, branch: service.Branch, autoDeploy: service.AutoDeploy,
	})...)
	if service.Port == nil {
		if service.Routing != nil {
			errs = append(errs, &FieldError{Path: path + ".routing", Err: ErrPortRequired})
		}
		if len(service.Domains) > 0 {
			errs = append(errs, &FieldError{Path: path + ".domains", Err: ErrPortRequired})
		}
		if service.Health != nil {
			errs = append(errs, &FieldError{Path: path + ".health", Err: ErrPortRequired})
		}
	}
	errs = append(errs, validateMount(path, service.Volume)...)
	if len(service.Regions) == 0 {
		errs = append(errs, &FieldError{Path: path + ".regions", Err: ErrNoRegions})
	}
	for _, name := range sortedKeys(service.Regions) {
		region := service.Regions[name]
		regionPath := path + ".regions." + name
		if region.CPU == "" || region.Memory == "" || region.Replicas == nil ||
			region.Replicas.Min == nil || region.Replicas.Max == nil {
			errs = append(errs, &FieldError{Path: regionPath, Err: ErrRegionIncomplete})
		}
		errs = append(errs, validateAutoscaling(regionPath, region.Autoscaling)...)
	}
	return errs
}

func validateOverride(path string, override Override) []error {
	errs := make([]error, 0, len(override.Regions))
	for _, name := range sortedKeys(override.Regions) {
		region := override.Regions[name]
		errs = append(errs, validateAutoscaling(path+".regions."+name, region.Autoscaling)...)
	}
	return errs
}

func validateDeploy(path string, deploy *Deploy) []error {
	if deploy == nil {
		return nil
	}
	var errs []error
	switch deploy.Restart {
	case "", RestartOnFailure:
		if outOfRange(deploy.MaxRestarts, MinRestarts, MaxRestarts) {
			errs = append(errs, &FieldError{Path: path + ".deploy.maxRestarts", Err: ErrMaxRestarts})
		}
	case RestartAlways, RestartNever:
		if deploy.MaxRestarts != nil {
			errs = append(errs, &FieldError{Path: path + ".deploy.maxRestarts", Err: ErrMaxRestartsMode})
		}
	default:
		errs = append(errs, &FieldError{Path: path + ".deploy.restart", Err: ErrRestart})
	}
	if outOfRange(deploy.Timeout, MinDeployTimeout, MaxDeployTimeout) {
		errs = append(errs, &FieldError{Path: path + ".deploy.timeout", Err: ErrDeployTimeout})
	}
	return errs
}

func validateObservability(path string, observability *Observability) []error {
	if observability != nil && outOfRange(observability.TraceSampling, 0, MaxTraceSampling) {
		return []error{&FieldError{Path: path + ".observability.traceSampling", Err: ErrTraceSampling}}
	}
	return nil
}

func validateAutoscaling(path string, autoscaling *Autoscaling) []error {
	if autoscaling == nil {
		return nil
	}
	if autoscaling.CPUTarget == nil {
		return []error{&FieldError{Path: path + ".autoscaling", Err: ErrAutoscalingTarget}}
	}
	return nil
}

// source is where a service or job gets its image: a public image or a build.
type source struct {
	image, dockerfile, context, repo, branch string
	autoDeploy                               *bool
}

// validateSource checks that an image comes without build settings, and a branch and autoDeploy with their repository.
func validateSource(path string, src source) []error {
	var errs []error
	hasBuildSettings := src.dockerfile != "" || src.context != "" || src.repo != ""
	if src.image != "" && hasBuildSettings {
		errs = append(errs, &FieldError{Path: path, Err: ErrImageWithBuild})
	}
	if src.branch != "" && src.repo == "" {
		errs = append(errs, &FieldError{Path: path + ".branch", Err: ErrNeedsRepo})
	}
	if src.autoDeploy != nil && src.repo == "" {
		errs = append(errs, &FieldError{Path: path + ".autoDeploy", Err: ErrNeedsRepo})
	}
	return errs
}

// outOfRange reports whether a set value lies outside lowest..highest.
func outOfRange(value *int32, lowest, highest int32) bool {
	return value != nil && (*value < lowest || *value > highest)
}

// IsDNSLabel reports whether name can name a partial or a service: a DNS label that starts with a letter.
func IsDNSLabel(name string) bool {
	return len(name) <= MaxServiceNameLength && dnsLabelPattern.MatchString(name)
}

// EnvironmentNames returns, sorted, the environments the file's overrides name.
func EnvironmentNames(file *File) []string {
	names := map[string]struct{}{}
	for _, service := range file.Services {
		for env := range service.Environments {
			names[env] = struct{}{}
		}
	}
	for _, job := range file.Jobs {
		for env := range job.Environments {
			names[env] = struct{}{}
		}
	}
	for _, bucket := range file.Buckets {
		for env := range bucket.Environments {
			names[env] = struct{}{}
		}
	}
	for _, volume := range file.Volumes {
		for env := range volume.Environments {
			names[env] = struct{}{}
		}
	}
	return sortedKeys(names)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

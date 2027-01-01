package v1alpha1

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation"
)

var (
	errAutoscalingTarget    = errors.New("enabled autoscaling needs a CPU target between 1 and 100")
	errResourceIDMissing    = errors.New("resourceId must be set")
	errEnvironmentIDMissing = errors.New("environmentId must be set")
	errWorkspaceIDMissing   = errors.New("workspaceId must be set")
	errTypeMissing          = errors.New("type must be set")
	errTypeSpec             = errors.New("a placement carries the spec of its type and no other")
	errEnvSecretNameMissing = errors.New("envSecretRef.name must be set")
	errEnvSecretRevision    = errors.New("envSecretRef.revision must be positive")
	errBucketNameInvalid    = errors.New(
		"bucketName must be 3 to 63 lowercase letters, digits and hyphens, starting and ending with a letter or digit",
	)
	errExpiryPrefixNotFolder = errors.New(
		`expiry rule prefix must be a folder such as "tmp/", or empty for every object`,
	)
	errCancelJobEmpty         = errors.New("cancelJobUids entries must not be empty")
	errDeploymentMissing      = errors.New("serviceSpec.deployment must be set")
	errImageMissing           = errors.New("image must be set")
	errCommandEntryEmpty      = errors.New("command entries must not be empty")
	errHealthPathMissing      = errors.New("healthCheck.path must be set")
	errHealthPathNoSlash      = errors.New("healthCheck.path must start with '/'")
	errHostnameMissing        = errors.New("routing.hostname must be set")
	errPathPrefixNoSlash      = errors.New("routing.pathPrefix must start with '/'")
	errIdleTimeoutNotPositive = errors.New("routing.idleTimeout must be positive")
	errResourcesMissing       = errors.New("serviceSpec.resources must be set")
	errCPUMissing             = errors.New("cpu must be set")
	errMemoryMissing          = errors.New("memory must be set")
	errDiskNotPositive        = errors.New("disk must be a positive quantity")
	errVolumeSize             = errors.New("volumeSpec.size must be a positive quantity")
	errVolumeIDMissing        = errors.New("volume.volumeId must be set")
	errVolumePath             = errors.New(
		`volume.path must be an absolute path below "/" without ":", ".." or a trailing "/"`,
	)
	errVolumeReplicas     = errors.New("a service with a volume runs one replica without autoscaling")
	errGraceNegative      = errors.New("healthCheck.startupGracePeriod cannot be negative")
	errRoutingWithoutPort = errors.New(
		"routing needs deployment.port: a service without a port receives no traffic",
	)
	errHealthWithoutPort = errors.New("healthCheck needs port: the HTTP check probes the service port")
)

// Size limits a ResourcesSpec must fall within. The API's GetConfig reports them so
// clients can offer only sizes that validate.
const (
	MinCPUMillis   = 100
	MaxCPUMillis   = 2000
	MinMemoryBytes = 32 * 1024 * 1024
	MaxMemoryBytes = 4 * 1024 * 1024 * 1024
	MinReplicas    = 1
	MaxReplicas    = 10
)

const (
	minServicePort         = 1
	maxServicePort         = 65535
	maxEnvVars             = 100
	maxCommandItems        = 100
	maxStartupGracePeriod  = 180
	minHealthInterval      = 5
	minHealthTimeout       = 1
	maxHealthTimeout       = 60
	minHealthFailThreshold = 1
	maxHealthFailThreshold = 10
)

// Bounds of a job's run limits.
const (
	MinJobTimeoutSeconds = 1
	MaxJobTimeoutSeconds = 24 * 60 * 60
	MaxJobRetries        = 5
	MaxJobManualRuns     = 10
	MaxJobCancelJobs     = 20
)

// Bounds of a bucket's expiry rules.
const (
	maxBucketExpiryRules  = 100
	maxBucketPrefixLength = 1024
	minBucketExpiryDays   = 1
	maxBucketExpiryDays   = 9999
)

// Bounds of a VolumeMount's user; a pod's user namespace maps 65536 users.
const (
	MinVolumeUser = 1
	MaxVolumeUser = 65535
)

// Bounds of a RestartPolicySpec and a deploy timeout.
const (
	MinRestarts             = 1
	MaxRestarts             = 5
	MinDeployTimeoutSeconds = 60
	MaxDeployTimeoutSeconds = 3600
)

var (
	dockerImagePattern = regexp.MustCompile(
		`^([a-z0-9\-._]+(:[0-9]+)?(/[a-z0-9\-._]+)*)(:[a-z0-9\-._]+)?(@sha256:[a-f0-9]{64})?$`,
	)
	envVarNamePattern   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	bucketNamePattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
	expiryPrefixPattern = regexp.MustCompile(`^([^/]+/)*$`)
)

// Validate checks the identity fields and the spec of the application's type.
func (spec *PlacementSpec) Validate() error {
	if spec.ResourceID == "" {
		return errResourceIDMissing
	}

	if spec.WorkspaceID == "" {
		return errWorkspaceIDMissing
	}

	if spec.EnvironmentID == "" {
		return errEnvironmentIDMissing
	}

	if spec.Type == "" {
		return errTypeMissing
	}

	if err := spec.validateTypeSpec(); err != nil {
		return err
	}
	if spec.Type == ResourceTypeService || spec.Type == ResourceTypeJob {
		if err := ValidateDisk(spec.Disk); err != nil {
			return err
		}
	}
	switch spec.Type {
	case ResourceTypeService:
		return validateServiceSpec(spec.ServiceSpec)
	case ResourceTypeJob:
		return spec.JobSpec.Validate()
	case ResourceTypeBucket:
		return spec.BucketSpec.Validate()
	case ResourceTypeVolume:
		return spec.VolumeSpec.Validate()
	default:
		return fmt.Errorf("unknown resource type: %s", spec.Type)
	}
}

// validateTypeSpec checks that the spec of the placement's type is set and no other is.
func (spec *PlacementSpec) validateTypeSpec() error {
	specs := [...]struct {
		resourceType string
		field        string
		set          bool
	}{
		{ResourceTypeService, "serviceSpec", spec.ServiceSpec != nil},
		{ResourceTypeJob, "jobSpec", spec.JobSpec != nil},
		{ResourceTypeBucket, "bucketSpec", spec.BucketSpec != nil},
		{ResourceTypeVolume, "volumeSpec", spec.VolumeSpec != nil},
	}
	for _, typeSpec := range specs {
		own := typeSpec.resourceType == spec.Type
		if own && !typeSpec.set {
			return fmt.Errorf("%w: %s type needs %s", errTypeSpec, spec.Type, typeSpec.field)
		}
		if !own && typeSpec.set {
			return fmt.Errorf("%w: %s type sets %s", errTypeSpec, spec.Type, typeSpec.field)
		}
	}
	return nil
}

// Validate checks a bucket's name, expiry rules and env Secret reference.
func (spec *BucketSpec) Validate() error {
	if !bucketNamePattern.MatchString(spec.BucketName) {
		return fmt.Errorf("%w, got %q", errBucketNameInvalid, spec.BucketName)
	}
	if len(spec.ExpiryRules) > maxBucketExpiryRules {
		return fmt.Errorf("expiryRules has %d entries (max %d)", len(spec.ExpiryRules), maxBucketExpiryRules)
	}
	prefixes := make(map[string]bool, len(spec.ExpiryRules))
	for _, rule := range spec.ExpiryRules {
		tooLong := utf8.RuneCountInString(rule.Prefix) > maxBucketPrefixLength
		if tooLong || !expiryPrefixPattern.MatchString(rule.Prefix) {
			return fmt.Errorf("%w, got %q", errExpiryPrefixNotFolder, rule.Prefix)
		}
		if rule.Days < minBucketExpiryDays || rule.Days > maxBucketExpiryDays {
			return fmt.Errorf("expiry rule %q: days must be between %d and %d, got %d",
				rule.Prefix, minBucketExpiryDays, maxBucketExpiryDays, rule.Days)
		}
		if prefixes[rule.Prefix] {
			return fmt.Errorf("two expiry rules cover the prefix %q", rule.Prefix)
		}
		prefixes[rule.Prefix] = true
	}
	if spec.EnvSecretRef != nil {
		return validateEnvSecretRef(spec.EnvSecretRef)
	}
	return nil
}

// Validate checks a volume's size.
func (spec *VolumeSpec) Validate() error {
	size, err := resource.ParseQuantity(spec.Size)
	if err != nil || size.Sign() <= 0 {
		return fmt.Errorf("%w, got %q", errVolumeSize, spec.Size)
	}
	return nil
}

// Validate checks which volume a service or job mounts, where, and the user it runs as.
func (mount *VolumeMount) Validate() error {
	if mount.VolumeID == "" {
		return errVolumeIDMissing
	}
	clean := path.Clean("/"+mount.Path) == mount.Path
	if !clean || mount.Path == "/" {
		return fmt.Errorf("%w, got %q", errVolumePath, mount.Path)
	}
	if strings.Contains(mount.Path, ":") {
		return fmt.Errorf("%w, got %q", errVolumePath, mount.Path)
	}
	if mount.User == nil {
		return nil
	}
	if *mount.User < MinVolumeUser || *mount.User > MaxVolumeUser {
		return fmt.Errorf("volume.user must be between %d and %d, got %d", MinVolumeUser, MaxVolumeUser, *mount.User)
	}
	return nil
}

// Validate checks a job spec's container, resources, schedule and run limits.
func (spec *JobSpec) Validate() error {
	if err := validateContainerSpec(&spec.Container); err != nil {
		return fmt.Errorf("invalid container: %w", err)
	}
	if err := spec.Resources.Validate(); err != nil {
		return fmt.Errorf("invalid resources: %w", err)
	}
	if spec.Volume != nil {
		if err := spec.Volume.Validate(); err != nil {
			return err
		}
	}
	if err := validateScheduleTimeZone(spec.TimeZone); err != nil {
		return err
	}
	if !spec.Manual() {
		if _, err := ParseCronSchedule(spec.Schedule, spec.TimeZone); err != nil {
			return err
		}
	}
	if spec.TimeoutSeconds < MinJobTimeoutSeconds || spec.TimeoutSeconds > MaxJobTimeoutSeconds {
		return fmt.Errorf("timeoutSeconds must be between %d and %d, got %d",
			MinJobTimeoutSeconds, MaxJobTimeoutSeconds, spec.TimeoutSeconds)
	}
	if spec.Retries < 0 || spec.Retries > MaxJobRetries {
		return fmt.Errorf("retries must be between 0 and %d, got %d", MaxJobRetries, spec.Retries)
	}
	if len(spec.ManualRuns) > MaxJobManualRuns {
		return fmt.Errorf("manualRuns has %d entries (max %d)", len(spec.ManualRuns), MaxJobManualRuns)
	}
	if err := validateRunIDs("manualRuns", spec.ManualRuns); err != nil {
		return err
	}
	if len(spec.CancelRunIDs) > MaxJobManualRuns {
		return fmt.Errorf("cancelRunIds has %d entries (max %d)", len(spec.CancelRunIDs), MaxJobManualRuns)
	}
	if err := validateRunIDs("cancelRunIds", spec.CancelRunIDs); err != nil {
		return err
	}
	if len(spec.CancelJobUIDs) > MaxJobCancelJobs {
		return fmt.Errorf("cancelJobUids has %d entries (max %d)", len(spec.CancelJobUIDs), MaxJobCancelJobs)
	}
	if slices.Contains(spec.CancelJobUIDs, "") {
		return errCancelJobEmpty
	}
	return nil
}

// validateServiceSpec validates the ServiceSpec
func validateServiceSpec(spec *ServiceSpec) error {
	if spec.Deployment == nil {
		return errDeploymentMissing
	}

	if err := validateServiceDeploymentSpec(spec.Deployment); err != nil {
		return fmt.Errorf("invalid deployment: %w", err)
	}

	if spec.Resources == nil {
		return errResourcesMissing
	}
	if err := spec.Resources.Validate(); err != nil {
		return fmt.Errorf("invalid resources: %w", err)
	}

	if spec.Volume != nil {
		if spec.Resources.Scalers.Enabled || spec.Resources.Replicas.Max != 1 {
			return errVolumeReplicas
		}
		if err := spec.Volume.Validate(); err != nil {
			return err
		}
	}

	if spec.Routing != nil {
		if spec.Deployment.Port == nil {
			return errRoutingWithoutPort
		}
		if err := validateRoutingSpec(spec.Routing); err != nil {
			return fmt.Errorf("invalid routing: %w", err)
		}
	}

	if err := spec.RestartPolicy.Validate(); err != nil {
		return err
	}
	return ValidateDeployTimeout(spec.DeployTimeoutSeconds)
}

// Validate checks the restart policy: on-failure takes a budget within its bounds, the other modes none.
func (spec *RestartPolicySpec) Validate() error {
	switch spec.Mode {
	case RestartOnFailure:
		if spec.MaxRestarts < MinRestarts || spec.MaxRestarts > MaxRestarts {
			return fmt.Errorf(
				"restartPolicy.maxRestarts must be between %d and %d, got %d",
				MinRestarts,
				MaxRestarts,
				spec.MaxRestarts,
			)
		}
	case RestartAlways, RestartNever:
		if spec.MaxRestarts != 0 {
			return fmt.Errorf("restartPolicy.maxRestarts applies only to %s, got %d under %s",
				RestartOnFailure, spec.MaxRestarts, spec.Mode)
		}
	default:
		return fmt.Errorf("restartPolicy.mode must be %s, %s or %s, got %q",
			RestartOnFailure, RestartAlways, RestartNever, spec.Mode)
	}
	return nil
}

// validateRunIDs checks manual run ids, which the controller puts on Job labels.
func validateRunIDs(field string, ids []string) error {
	for _, id := range ids {
		if id == "" {
			return fmt.Errorf("%s entries must not be empty", field)
		}
		if problems := validation.IsValidLabelValue(id); len(problems) > 0 {
			return fmt.Errorf("%s entry %q: %s", field, id, strings.Join(problems, "; "))
		}
	}
	return nil
}

// ValidateDeployTimeout checks a deploy timeout against its bounds.
func ValidateDeployTimeout(seconds int32) error {
	if seconds < MinDeployTimeoutSeconds || seconds > MaxDeployTimeoutSeconds {
		return fmt.Errorf("deployTimeoutSeconds must be between %d and %d, got %d",
			MinDeployTimeoutSeconds, MaxDeployTimeoutSeconds, seconds)
	}
	return nil
}

// validateServiceDeploymentSpec validates the ServiceDeploymentSpec
func validateServiceDeploymentSpec(spec *ServiceDeploymentSpec) error {
	if err := validateContainerSpec(&spec.ContainerSpec); err != nil {
		return err
	}

	if spec.Port != nil {
		if err := ValidatePort(*spec.Port); err != nil {
			return err
		}
	}

	if spec.HealthCheck != nil {
		if spec.Port == nil {
			return errHealthWithoutPort
		}
		if err := spec.HealthCheck.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// validateContainerSpec checks the container fields every resource type shares.
func validateContainerSpec(spec *ContainerSpec) error {
	// Keep the platform enum aligned with internal/workloadplatform.
	if spec.Platform != "linux/amd64" && spec.Platform != "linux/arm64" {
		return fmt.Errorf("unsupported workload platform %q", spec.Platform)
	}
	// Image validation (required)
	if spec.Image == "" {
		return errImageMissing
	}
	if !dockerImagePattern.MatchString(spec.Image) {
		return fmt.Errorf("image format invalid: %q (must include registry, image name, and tag/digest)", spec.Image)
	}
	if !strings.Contains(spec.Image, ":") && !strings.Contains(spec.Image, "@") {
		return fmt.Errorf("image %q must include a tag (e.g., :v1.0) or digest (e.g., @sha256:...)", spec.Image)
	}

	if err := ValidateCommand(spec.Command); err != nil {
		return err
	}
	if err := ValidateArgs(spec.Args); err != nil {
		return err
	}

	if err := ValidateEnv(spec.Env); err != nil {
		return err
	}

	if spec.EnvSecretRef != nil {
		return validateEnvSecretRef(spec.EnvSecretRef)
	}
	return nil
}

// ValidatePort checks the container port a service listens on.
func ValidatePort(port int32) error {
	if port < minServicePort || port > maxServicePort {
		return fmt.Errorf("port must be between %d and %d, got %d", minServicePort, maxServicePort, port)
	}
	return nil
}

// ValidateCommand checks the command that replaces the image ENTRYPOINT.
func ValidateCommand(command []string) error {
	if len(command) > maxCommandItems {
		return fmt.Errorf("command has %d entries (max %d)", len(command), maxCommandItems)
	}
	if slices.Contains(command, "") {
		return errCommandEntryEmpty
	}
	return nil
}

// ValidateArgs checks the args that replace the image CMD.
func ValidateArgs(args []string) error {
	if len(args) > maxCommandItems {
		return fmt.Errorf("args has %d entries (max %d)", len(args), maxCommandItems)
	}
	return nil
}

// ValidateEnv checks the names and count of a service's environment variables.
func ValidateEnv(env map[string]string) error {
	if len(env) > maxEnvVars {
		return fmt.Errorf("too many environment variables: %d (max %d)", len(env), maxEnvVars)
	}
	for name := range env {
		if !envVarNamePattern.MatchString(name) {
			return fmt.Errorf(
				"invalid environment variable name %q "+
					"(must start with letter or underscore, contain only alphanumeric and underscore)",
				name,
			)
		}
	}
	return nil
}

func validateEnvSecretRef(ref *EnvSecretRef) error {
	if ref.Name == "" {
		return errEnvSecretNameMissing
	}
	if ref.Revision < 1 {
		return errEnvSecretRevision
	}
	return nil
}

// validateCPUQuantity validates the CPU format and bounds.
func validateCPUQuantity(cpu string) error {
	qty, err := resource.ParseQuantity(cpu)
	if err != nil {
		return fmt.Errorf("invalid CPU format: %s", cpu)
	}

	minCPU := resource.NewMilliQuantity(MinCPUMillis, resource.DecimalSI)
	maxCPU := resource.NewMilliQuantity(MaxCPUMillis, resource.DecimalSI)

	if qty.Cmp(*minCPU) < 0 {
		return fmt.Errorf("CPU %s is below minimum (%dm)", cpu, MinCPUMillis)
	}
	if qty.Cmp(*maxCPU) > 0 {
		return fmt.Errorf("CPU %s exceeds maximum (%dm)", cpu, MaxCPUMillis)
	}

	return nil
}

// validateMemoryQuantity validates the memory format and bounds.
func validateMemoryQuantity(memory string) error {
	qty, err := resource.ParseQuantity(memory)
	if err != nil {
		return fmt.Errorf("invalid memory format: %s", memory)
	}

	minMem := resource.NewQuantity(MinMemoryBytes, resource.BinarySI)
	maxMem := resource.NewQuantity(MaxMemoryBytes, resource.BinarySI)

	if qty.Cmp(*minMem) < 0 {
		return fmt.Errorf("memory %s is below minimum (%s)", memory, minMem)
	}
	if qty.Cmp(*maxMem) > 0 {
		return fmt.Errorf("memory %s exceeds maximum (%s)", memory, maxMem)
	}

	return nil
}

// Validate checks a health check's path and timings.
func (spec *HealthCheckSpec) Validate() error {
	if spec.Path == "" {
		return errHealthPathMissing
	}
	if !strings.HasPrefix(spec.Path, "/") {
		return errHealthPathNoSlash
	}

	if spec.StartupGracePeriod < 0 {
		return errGraceNegative
	}
	if spec.StartupGracePeriod > maxStartupGracePeriod {
		return fmt.Errorf(
			"healthCheck.startupGracePeriod cannot exceed %d seconds, got %d",
			maxStartupGracePeriod,
			spec.StartupGracePeriod,
		)
	}

	if spec.Interval < minHealthInterval {
		return fmt.Errorf("healthCheck.interval must be at least %d seconds, got %d", minHealthInterval, spec.Interval)
	}

	if spec.Timeout < minHealthTimeout || spec.Timeout > maxHealthTimeout {
		return fmt.Errorf(
			"healthCheck.timeout must be between %d and %d seconds, got %d",
			minHealthTimeout,
			maxHealthTimeout,
			spec.Timeout,
		)
	}

	if spec.Timeout >= spec.Interval {
		return fmt.Errorf(
			"healthCheck.timeout must be less than healthCheck.interval, got timeout %d and interval %d seconds",
			spec.Timeout,
			spec.Interval,
		)
	}

	if spec.FailThreshold < minHealthFailThreshold || spec.FailThreshold > maxHealthFailThreshold {
		return fmt.Errorf(
			"healthCheck.failThreshold must be between %d and %d, got %d",
			minHealthFailThreshold,
			maxHealthFailThreshold,
			spec.FailThreshold,
		)
	}

	return nil
}

// Validate validates the ResourcesSpec
func (spec *ResourcesSpec) Validate() error {
	if err := spec.ContainerResources.Validate(); err != nil {
		return err
	}

	if spec.Replicas.Min < MinReplicas {
		return fmt.Errorf("replicas.min must be at least %d, got %d", MinReplicas, spec.Replicas.Min)
	}
	if spec.Replicas.Max > MaxReplicas {
		return fmt.Errorf("replicas.max cannot exceed %d, got %d", MaxReplicas, spec.Replicas.Max)
	}
	if spec.Replicas.Max < spec.Replicas.Min {
		return fmt.Errorf("replicas.max (%d) must be >= replicas.min (%d)", spec.Replicas.Max, spec.Replicas.Min)
	}

	if spec.Scalers.Enabled {
		if cpu := spec.Scalers.CPUTarget; cpu < 1 || cpu > 100 {
			return errAutoscalingTarget
		}
	}
	return nil
}

// Validate checks the CPU and memory quantities against the size limits.
func (spec *ContainerResources) Validate() error {
	if spec.CPU == "" {
		return errCPUMissing
	}
	if err := validateCPUQuantity(spec.CPU); err != nil {
		return fmt.Errorf("cpu: %w", err)
	}

	if spec.Memory == "" {
		return errMemoryMissing
	}
	if err := validateMemoryQuantity(spec.Memory); err != nil {
		return fmt.Errorf("memory: %w", err)
	}
	return nil
}

// ValidateDisk checks that disk is a positive Kubernetes quantity.
func ValidateDisk(disk string) error {
	qty, err := resource.ParseQuantity(disk)
	if err != nil || qty.Sign() <= 0 {
		return fmt.Errorf("%w, got %q", errDiskNotPositive, disk)
	}
	return nil
}

// validateRoutingSpec validates the RoutingSpec
func validateRoutingSpec(spec *RoutingSpec) error {
	if spec.HostName == "" {
		return errHostnameMissing
	}

	return ValidateRoute(spec.PathPrefix, spec.IdleTimeout)
}

// ValidateRoute checks the path prefix and idle timeout of a service's HTTP route.
func ValidateRoute(pathPrefix string, idleTimeout int32) error {
	if !strings.HasPrefix(pathPrefix, "/") {
		return errPathPrefixNoSlash
	}
	if idleTimeout < 1 {
		return errIdleTimeoutNotPositive
	}
	return nil
}

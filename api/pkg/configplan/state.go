package configplan

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"

	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"

	"github.com/team-loco/loco/api/pkg/servicedefaults"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/observabilityconfig"
)

const (
	pathImage      = "image"
	pathDockerfile = "dockerfile"
	pathContext    = "context"
	pathCommand    = "command"
	pathArgs       = "args"

	pathPort    = "port"
	pathHealth  = "health"
	pathRouting = "routing"
	pathDomains = "domains"
	pathEnv     = "env"
	pathRegions = "regions"
	pathEnabled = "enabled"
	pathDeploy  = "deploy"

	pathInjectOtel    = "observability.injectOtel"
	pathTraceSampling = "observability.traceSampling"

	listSeparator = ", "
)

// enabledChange and disabledChange are the one change of a service the environment starts or
// stops running; the planner emits them outside the field diff.
var (
	enabledChange  = Change{Path: pathEnabled, Before: "false", After: "true"}
	disabledChange = Change{Path: pathEnabled, Before: "true", After: "false"}
)

// State is a service as the planner compares it: the file service with the API defaults
// filled in, or the live service as the environment runs it. Image is the digest-pinned
// reference of an image service and empty for a service built from source; Context is set for
// a service built from source and empty for an image service, and Dockerfile is set for a
// source service built from a Dockerfile and empty for one built with Railpack. Repository and
// Branch are set for a source service built from a GitHub repository, whose Context is the
// folder inside it, and AutoDeploy then says whether a push to the branch deploys it.
type State struct {
	Observability observabilityconfig.Config
	Image         string
	// ImageVolumes are the folders the image of a declared service or job declares with VOLUME.
	ImageVolumes []string
	Command      []string
	Args         []string
	Dockerfile   string
	Context      string
	Repository   string
	Branch       string
	AutoDeploy   bool
	Port         *int32
	Health       *Health
	Routing      *Routing
	Domains      []string
	Env          map[string]string
	Regions      map[string]Region
	Deploy       *locofile.Deploy
	Job          *Job
	Bucket       *Bucket
	Volume       *Volume
	// Mount is the volume a service or job uses, by name.
	Mount *locofile.VolumeMount
}

// Type is the kind of resource the state describes.
func (s State) Type() resourcev1.ResourceType {
	switch {
	case s.Job != nil:
		return resourcev1.ResourceType_RESOURCE_TYPE_JOB
	case s.Bucket != nil:
		return resourcev1.ResourceType_RESOURCE_TYPE_BUCKET
	case s.Volume != nil:
		return resourcev1.ResourceType_RESOURCE_TYPE_VOLUME
	default:
		return resourcev1.ResourceType_RESOURCE_TYPE_SERVICE
	}
}

// builds reports whether the state runs an image Loco builds from source.
func (s State) builds() bool {
	return s.Image == "" && !s.Stores()
}

// Stores reports whether the state is a bucket or a volume, which hold data and run nothing.
func (s State) Stores() bool {
	return s.Bucket != nil || s.Volume != nil
}

// buildSource is what a build of the state is made from.
type buildSource struct {
	dockerfile, context, repository, branch string
}

func (s State) buildSource() buildSource {
	return buildSource{dockerfile: s.Dockerfile, context: s.Context, repository: s.Repository, branch: s.Branch}
}

// Health is a service health check with every field set.
type Health struct {
	Path               string
	Interval           int32
	Timeout            int32
	FailThreshold      int32
	StartupGracePeriod int32
}

// Routing is the HTTP routing of a service with every field set.
type Routing struct {
	PathPrefix  string
	IdleTimeout int32
}

// Region is the placement of a service in one region.
type Region struct {
	CPU         string
	Memory      string
	MinReplicas int32
	MaxReplicas int32
	Autoscaling *Autoscaling
}

// Autoscaling holds the average CPU utilization percent autoscaling follows.
type Autoscaling struct {
	CPUTarget int32
}

func fileState(service locofile.Service, pinnedImage string, defaults servicedefaults.Defaults) State {
	observability := observabilityconfig.Defaults()
	if settings := service.Observability; settings != nil {
		observability = observabilityconfig.Resolve(nil, &deploymentv1.ObservabilityConfig{
			InjectOtel:    settings.InjectOtel,
			TraceSampling: settings.TraceSampling,
		})
	}
	state := State{
		Observability: observability,
		Image:         pinnedImage,
		Command:       service.Command,
		Args:          service.Args,
		Port:          service.Port,
		Domains:       service.Domains,
		Env:           maps.Clone(service.Env),
		Regions:       make(map[string]Region, len(service.Regions)),
		Deploy:        service.Deploy,
		Mount:         service.Volume,
	}
	if pinnedImage == "" {
		state.Dockerfile = service.Dockerfile
		state.Context = cmp.Or(service.Context, locofile.DefaultContext)
	}
	if service.Health != nil {
		health := fileHealth(*service.Health, defaults)
		state.Health = &health
	}
	if service.Port != nil {
		pathPrefix, idleTimeout := defaults.Routing("", 0)
		routing := Routing{PathPrefix: pathPrefix, IdleTimeout: idleTimeout}
		if service.Routing != nil {
			routing.PathPrefix, _ = defaults.Routing(service.Routing.PathPrefix, 0)
			if service.Routing.IdleTimeout != nil {
				routing.IdleTimeout = *service.Routing.IdleTimeout
			}
		}
		state.Routing = &routing
	}
	for name, region := range service.Regions {
		state.Regions[name] = fileRegion(region)
	}
	return state
}

func fileHealth(health locofile.Health, defaults servicedefaults.Defaults) Health {
	filled := Health(defaults.Health())
	if health.Path != "" {
		filled.Path = health.Path
	}
	if health.Interval != nil {
		filled.Interval = *health.Interval
	}
	if health.Timeout != nil {
		filled.Timeout = *health.Timeout
	}
	if health.FailThreshold != nil {
		filled.FailThreshold = *health.FailThreshold
	}
	if health.StartupGracePeriod != nil {
		filled.StartupGracePeriod = *health.StartupGracePeriod
	}
	return filled
}

func fileRegion(region locofile.Region) Region {
	filled := Region{CPU: region.CPU, Memory: region.Memory}
	if region.Replicas != nil {
		if region.Replicas.Min != nil {
			filled.MinReplicas = *region.Replicas.Min
		}
		if region.Replicas.Max != nil {
			filled.MaxReplicas = *region.Replicas.Max
		}
	}
	if region.Autoscaling != nil {
		filled.Autoscaling = &Autoscaling{CPUTarget: *region.Autoscaling.CPUTarget}
	}
	return filled
}

func flatten(state *State) map[string]string {
	if state == nil {
		return map[string]string{}
	}
	if state.Bucket != nil {
		fields := map[string]string{}
		flattenBucket(state.Bucket, fields)
		return fields
	}
	if state.Volume != nil {
		return flattenVolume(state.Volume)
	}
	fields := map[string]string{
		pathInjectOtel:    strconv.FormatBool(state.Observability.InjectOtel),
		pathTraceSampling: formatInt(state.Observability.TraceSampling),
		pathDomains:       formatList(state.Domains),
	}
	if state.Port != nil {
		fields[pathPort] = formatInt(*state.Port)
	}
	if state.Health != nil {
		fields[pathHealth+".path"] = state.Health.Path
		fields[pathHealth+".interval"] = formatInt(state.Health.Interval)
		fields[pathHealth+".timeout"] = formatInt(state.Health.Timeout)
		fields[pathHealth+".failThreshold"] = formatInt(state.Health.FailThreshold)
		fields[pathHealth+".startupGracePeriod"] = formatInt(state.Health.StartupGracePeriod)
	}
	if state.Deploy != nil && state.Deploy.Restart != "" {
		fields[pathDeploy+".restart"] = state.Deploy.Restart
	}
	if state.Deploy != nil && state.Deploy.MaxRestarts != nil {
		fields[pathDeploy+".maxRestarts"] = formatInt(*state.Deploy.MaxRestarts)
	}
	if state.Deploy != nil && state.Deploy.Timeout != nil {
		fields[pathDeploy+".timeout"] = formatInt(*state.Deploy.Timeout)
	}
	if state.Image != "" {
		fields[pathImage] = state.Image
	}
	if len(state.Command) > 0 {
		fields[pathCommand] = formatWords(state.Command)
	}
	if len(state.Args) > 0 {
		fields[pathArgs] = formatWords(state.Args)
	}
	if state.Dockerfile != "" {
		fields[pathDockerfile] = state.Dockerfile
	}
	if state.Context != "" {
		fields[pathContext] = state.Context
	}
	if state.Repository != "" {
		fields[pathRepo] = state.Repository
		fields[pathBranch] = state.Branch
		fields[PathAutoDeploy] = strconv.FormatBool(state.AutoDeploy)
	}
	if state.Routing != nil {
		fields[pathRouting+".pathPrefix"] = state.Routing.PathPrefix
		fields[pathRouting+".idleTimeout"] = formatInt(state.Routing.IdleTimeout)
	}
	for key, value := range state.Env {
		fields[pathEnv+"."+key] = value
	}
	flattenMount(state.Mount, fields)
	if state.Job != nil {
		flattenJob(state.Job, fields)
	}
	for name, region := range state.Regions {
		prefix := pathRegions + "." + name + "."
		fields[prefix+"cpu"] = region.CPU
		fields[prefix+"memory"] = region.Memory
		if state.Job != nil {
			continue
		}
		fields[prefix+"replicas.min"] = formatInt(region.MinReplicas)
		fields[prefix+"replicas.max"] = formatInt(region.MaxReplicas)
		if region.Autoscaling != nil {
			fields[prefix+"autoscaling.cpuTarget"] = formatInt(region.Autoscaling.CPUTarget)
		}
	}
	return fields
}

// Diff is each field path whose value differs between before and after, in path order.
func Diff(before, after *State) []Change {
	if storeNotInEnvironment(before, after) {
		before = nil
	}
	beforeFields := flatten(before)
	afterFields := flatten(after)
	if after != nil && after.Image != "" {
		// An image service keeps its saved repository for a later source build.
		delete(beforeFields, pathRepo)
		delete(beforeFields, pathBranch)
		delete(beforeFields, PathAutoDeploy)
	}
	paths := make(map[string]struct{}, len(beforeFields)+len(afterFields))
	for path := range beforeFields {
		paths[path] = struct{}{}
	}
	for path := range afterFields {
		paths[path] = struct{}{}
	}
	var changes []Change
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		if beforeFields[path] == afterFields[path] {
			continue
		}
		changes = append(changes, Change{Path: path, Before: beforeFields[path], After: afterFields[path]})
	}
	return changes
}

// storeNotInEnvironment reports whether after is a bucket or volume the environment does not hold yet,
// whose before is the state of the resource without this environment's configuration.
func storeNotInEnvironment(before, after *State) bool {
	if before == nil || after == nil {
		return false
	}
	return after.Stores() && !before.Stores()
}

func formatInt(value int32) string {
	return strconv.FormatInt(int64(value), 10)
}

// formatWords formats command or args entries as a list of quoted strings.
func formatWords(words []string) string {
	quoted := make([]string, len(words))
	for i, word := range words {
		quoted[i] = strconv.Quote(word)
	}
	return formatList(quoted)
}

func formatList(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return "[" + strings.Join(values, listSeparator) + "]"
}

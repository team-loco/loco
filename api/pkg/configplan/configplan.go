// Package configplan diffs the services a loco.yaml file declares for one environment against
// the services that environment runs, and returns the operations an apply would perform.
package configplan

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"

	"github.com/team-loco/loco/api/pkg/appdomain"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	"github.com/team-loco/loco/api/pkg/varref"
	"github.com/team-loco/loco/internal/locofile"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// Kind is what an operation does to a service.
type Kind int

const (
	KindCreate Kind = iota + 1
	KindUpdate
	KindDelete
	KindImport
)

// Service is a service, job, bucket or volume as the environment runs it. Partial is empty when no file owns it.
// Built is true when a succeeded build exists for it, RunningRegions are the regions where it
// has an active deployment in the environment, and Elsewhere is true when another environment
// of the workspace has one. A service the file dropped is deleted only from the environment
// the plan targets; one that has nothing in this environment but runs elsewhere needs no
// operation here.
type Service struct {
	Name           string
	Type           resourcev1.ResourceType
	Partial        string
	Built          bool
	RunningRegions []string
	Elsewhere      bool
	State          State
	// RunningStates are the states with the image, variables, command and args each live
	// deployment runs, one per deployment whose run settings differ from the stored ones in State,
	// as after a canceled deploy or a deploy to some regions only.
	RunningStates []State
	// Disk is where the environment holds a volume, nil for anything else.
	Disk *Disk
}

// Running reports whether the service has an active deployment in the environment.
func (s Service) Running() bool {
	return len(s.RunningRegions) > 0
}

// here reports whether the environment has anything of the service to delete. A stopped service that another
// environment has too keeps its domains and its volume here.
func (s Service) here() bool {
	if s.Type == resourcev1.ResourceType_RESOURCE_TYPE_VOLUME {
		return s.State.Volume != nil && !s.Disk.Deleting
	}
	if !s.Elsewhere || s.Running() {
		return true
	}
	return len(s.State.Domains) != 0 || s.State.Mount != nil
}

// ImageResult is the outcome of resolving one image reference from the file to a digest.
type ImageResult struct {
	Pinned string
	// Volumes are the folders the image declares with VOLUME.
	Volumes []string
	Err     error
}

// Input is everything the planner needs. Services, Jobs, Buckets and Volumes are the file's entries
// resolved for the environment, Disabled the services and jobs the environment turns off,
// FileEnvironments the environment names the file mentions, Environments the
// names that exist in the workspace, Clusters the cluster a deployment to each region lands on,
// References the environment's secrets and the workspace's resources the variables refer to,
// SecretSizes the value size in bytes of each secret, MaxSecretBytes the largest total of name
// and value bytes the secrets of one placement may carry, Images a resolution for every
// image reference the services use, and Sources a resolution for every repo and branch they build from.
type Input struct {
	Partial          string
	Services         map[string]locofile.Service
	Jobs             map[string]locofile.Job
	Buckets          map[string]locofile.Bucket
	Volumes          map[string]locofile.Volume
	Disabled         map[string]Disabled
	FileEnvironments []string
	Environments     []string
	Clusters         []appdomain.Cluster
	References       varref.Environment
	SecretSizes      map[string]int64
	MaxSecretBytes   int64
	Live             []Service
	Defaults         servicedefaults.Defaults
	Images           map[string]ImageResult
	Sources          map[Source]SourceResult
	Now              time.Time
	// VolumeRetention is how long Loco keeps a deleted volume outside a preview.
	VolumeRetention time.Duration
	// Preview is the slug of the preview environment the plan is for, empty for a standard one.
	Preview string
}

// Disabled is a service or job the file turns off in the environment, with the volume the file gives it.
type Disabled struct {
	Type  resourcev1.ResourceType
	Mount *locofile.VolumeMount
}

// Change is one field an apply would set.
type Change struct {
	Path   string
	Before string
	After  string
}

// Operation is what an apply would do to one service. Desired is the service as the apply
// writes it, with the API defaults filled in; it is zero for a delete and for one the file disables.
type Operation struct {
	Kind        Kind
	Service     string
	Changes     []Change
	Destructive bool
	NeedsDeploy bool
	Desired     State
	Type        resourcev1.ResourceType
	// Disabled marks the service or job the file turns off in the environment.
	Disabled bool
	// LeavesVolume marks an update that takes the service or job off the volume it has.
	LeavesVolume bool
	// Warnings say what the operation does to data that its changes do not show.
	Warnings []string
}

// Error is one reason the plan cannot be applied.
type Error struct {
	Service string
	Path    string
	Err     error
}

// Plan is the operations in service name order, or the errors that stop an apply. A plan with
// errors has no operations. Desired is every service of the file as the apply writes it, with
// the API defaults filled in, including the services the operations leave unchanged, and
// Resolved its variables with their references resolved.
type Plan struct {
	Operations []Operation
	Errors     []Error
	Desired    map[string]State
	Resolved   map[string]varref.Resolved
}

// Compute builds the plan. It returns an error only when the input violates its contract.
func Compute(in Input) (Plan, error) {
	plan := Plan{Desired: make(map[string]State, len(in.Services)+len(in.Jobs)+len(in.Buckets)+len(in.Volumes))}
	plan.Errors = append(plan.Errors, unknownEnvironments(in)...)

	live := make(map[string]Service, len(in.Live))
	for _, service := range in.Live {
		live[service.Name] = service
	}

	for _, name := range declaredNames(in) {
		if waitsForItsService(name, live[name], in.Disabled) {
			continue
		}
		desired, stateErrs, err := declaredState(name, in)
		if err != nil {
			return Plan{}, err
		}
		plan.Errors = append(plan.Errors, stateErrs...)
		plan.Desired[name] = desired

		current, exists := live[name]
		if desired.Volume != nil {
			plan.Errors = append(plan.Errors, volumeErrors(name, current, desired.Volume, in.Clusters)...)
		}
		switch {
		case exists && current.Type != desired.Type():
			plan.Errors = append(plan.Errors, Error{Service: name, Err: kindChanged(current)})
		case exists && movesBucket(current, desired):
			moved := ErrBucketRegionFixed.Detail("%s to %s", current.State.Bucket.Region, desired.Bucket.Region)
			plan.Errors = append(plan.Errors, Error{Service: name, Path: PathRegion, Err: moved})
		case !exists:
			// A bucket stays on the cluster that holds it, so only a new one needs its region's cluster.
			if desired.Bucket != nil {
				plan.Errors = append(plan.Errors, validateBucketRegion(name, desired.Bucket, in.Clusters)...)
			}
			plan.Operations = append(plan.Operations, Operation{
				Kind:        KindCreate,
				Service:     name,
				Changes:     Diff(nil, &desired),
				NeedsDeploy: desired.builds(),
				Desired:     desired,
				Type:        desired.Type(),
			})
		case current.Partial == in.Partial:
			op := Update(current, desired)
			if len(op.Changes) != 0 || op.NeedsDeploy {
				plan.Operations = append(plan.Operations, op)
			}
		case current.Partial == "":
			op := Update(current, desired)
			op.Kind = KindImport
			plan.Operations = append(plan.Operations, op)
		default:
			owned := fmt.Errorf("%w: %s", ErrOwnedByOtherPartial, current.Partial)
			plan.Errors = append(plan.Errors, Error{Service: name, Err: owned})
		}
	}

	for _, name := range slices.Sorted(maps.Keys(in.Disabled)) {
		current, exists := live[name]
		if !exists {
			continue
		}
		op, changes := turnOff(current, in.Disabled[name], in.Partial)
		if !changes {
			continue
		}
		if current.Type != in.Disabled[name].Type {
			plan.Errors = append(plan.Errors, Error{Service: name, Err: kindChanged(current)})
			continue
		}
		if current.Partial != in.Partial && current.Partial != "" {
			owned := fmt.Errorf("%w: %s", ErrOwnedByOtherPartial, current.Partial)
			plan.Errors = append(plan.Errors, Error{Service: name, Err: owned})
			continue
		}
		plan.Operations = append(plan.Operations, op)
	}

	for _, name := range slices.Sorted(maps.Keys(live)) {
		service := live[name]
		if service.Partial != in.Partial || !service.here() {
			continue
		}
		if _, inFile := plan.Desired[name]; inFile {
			continue
		}
		if _, disabled := in.Disabled[name]; disabled {
			continue
		}
		plan.Operations = append(plan.Operations, Operation{
			Kind:        KindDelete,
			Service:     name,
			Destructive: true,
			Type:        service.Type,
			Warnings:    deleteWarnings(service, in),
		})
	}
	slices.SortFunc(plan.Operations, func(a, b Operation) int {
		return strings.Compare(a.Service, b.Service)
	})
	references := withoutDeleted(in.References, plan.Operations)
	resolved, refErrs := ResolveReferences(references, in.SecretSizes, in.MaxSecretBytes, plan.Desired)
	plan.Resolved = resolved
	plan.Errors = append(plan.Errors, refErrs...)

	if len(plan.Errors) > 0 {
		plan.Operations = nil
		plan.Desired = nil
		plan.Resolved = nil
	}
	return plan, nil
}

// withoutDeleted is references without the resources the operations delete.
func withoutDeleted(references varref.Environment, operations []Operation) varref.Environment {
	resources := maps.Clone(references.Resources)
	for _, op := range operations {
		if op.Kind == KindDelete {
			delete(resources, op.Service)
		}
	}
	return varref.Environment{Secrets: references.Secrets, Resources: resources}
}

// ResolveReferences resolves the variables of every desired service and job against the
// environment references, with the file's services, buckets and volumes in place of what the
// environment runs. It leaves out a service or job that validateDesired refuses for its variables.
// sizes holds the value size of each secret, and maxSecretBytes the largest
// secret total one placement may carry.
func ResolveReferences(
	references varref.Environment,
	sizes map[string]int64,
	maxSecretBytes int64,
	desired map[string]State,
) (map[string]varref.Resolved, []Error) {
	env := varref.Environment{Secrets: references.Secrets, Resources: maps.Clone(references.Resources)}
	if env.Resources == nil {
		env.Resources = make(map[string]varref.Target, len(desired))
	}
	for name, state := range desired {
		live, exists := references.Resources[name]
		switch {
		case state.Bucket != nil:
			env.Resources[name] = bucketTarget(name, state.Bucket, live, exists)
		case state.Job == nil && state.Volume == nil:
			env.Resources[name] = referenceTarget(state)
		}
	}
	sizes = withPlannedBucketSecret(sizes)
	resolvedByName := make(map[string]varref.Resolved, len(desired))
	var errs []Error
	for _, name := range slices.Sorted(maps.Keys(desired)) {
		state := desired[name]
		if state.Stores() || locoControllerV1.ValidateEnv(state.Env) != nil {
			continue
		}
		resolved, err := env.Resolve(name, referenceTarget(state), state.Env)
		if errors.Is(err, varref.ErrTotalTooLarge) {
			errs = append(errs, Error{Service: name, Path: pathEnv, Err: err})
			continue
		}
		if err != nil {
			for _, variable := range varref.VariableErrors(err) {
				errs = append(errs, Error{Service: name, Path: pathEnv + "." + variable.Name, Err: variable})
			}
			continue
		}
		if total := varref.SecretBytes(resolved.Secret, sizes); total > maxSecretBytes {
			tooLarge := ErrSecretsTooLarge.Detail("%d bytes over a limit of %d", total, maxSecretBytes)
			errs = append(errs, Error{Service: name, Path: pathEnv, Err: tooLarge})
			continue
		}
		resolvedByName[name] = resolved
	}
	return resolvedByName, errs
}

func referenceTarget(state State) varref.Target {
	target := varref.Target{Env: state.Env}
	if state.Port != nil {
		target.Port = *state.Port
	}
	if len(state.Domains) > 0 {
		target.PublicHost = state.Domains[0]
	}
	return target
}

func unknownEnvironments(in Input) []Error {
	var errs []Error
	for _, name := range slices.Sorted(slices.Values(in.FileEnvironments)) {
		if slices.Contains(in.Environments, name) {
			continue
		}
		unknown := fmt.Errorf("%w: %s", ErrUnknownEnvironment, name)
		errs = append(errs, Error{Path: "environments." + name, Err: unknown})
	}
	return errs
}

// declaredState is a service, job, bucket or volume of the file as the apply would write it, with the
// errors that stop it.
func declaredState(name string, in Input) (State, []Error, error) {
	if bucket, isBucket := in.Buckets[name]; isBucket {
		return bucketFileState(bucket), nil, nil
	}
	if volume, isVolume := in.Volumes[name]; isVolume {
		return State{Volume: &Volume{Region: volume.Region, SizeGiB: volume.SizeGiB()}}, nil, nil
	}
	service, isService := in.Services[name]
	job := in.Jobs[name]
	image := job.Image
	source := Source{Repo: job.Repo, Branch: job.Branch}
	autoDeploy := job.AutoDeploy
	if isService {
		image = service.Image
		source = Source{Repo: service.Repo, Branch: service.Branch}
		autoDeploy = service.AutoDeploy
	}
	errs := checkImage(name, image, in)
	pinned, err := pinnedImage(image, in.Images)
	if err != nil {
		return State{}, nil, err
	}
	var desired State
	if isService {
		desired = fileState(service, pinned, in.Defaults)
	} else {
		desired = jobFileState(job, pinned)
		errs = append(errs, validateSchedule(name, desired.Job, in.Defaults.JobMinInterval, in.Now)...)
	}
	desired.ImageVolumes = in.Images[image].Volumes
	errs = append(errs, setSource(name, &desired, source, autoDeploy, in.Sources)...)
	return desired, append(errs, ValidateState(name, desired, in.Clusters, in.Preview)...), nil
}

// declaredNames returns, sorted, the names of the file's services, jobs, buckets and volumes.
func declaredNames(in Input) []string {
	names := slices.Collect(maps.Keys(in.Services))
	names = slices.AppendSeq(names, maps.Keys(in.Jobs))
	names = slices.AppendSeq(names, maps.Keys(in.Buckets))
	names = slices.AppendSeq(names, maps.Keys(in.Volumes))
	slices.Sort(names)
	return names
}

func kindChanged(current Service) error {
	return fmt.Errorf("%w: %s is a %s", ErrKindChanged, current.Name, typeName(current.Type))
}

func typeName(resourceType resourcev1.ResourceType) string {
	switch resourceType {
	case resourcev1.ResourceType_RESOURCE_TYPE_JOB:
		return "job"
	case resourcev1.ResourceType_RESOURCE_TYPE_BUCKET:
		return "bucket"
	case resourcev1.ResourceType_RESOURCE_TYPE_VOLUME:
		return "volume"
	default:
		return "service"
	}
}

func checkImage(name, image string, in Input) []Error {
	var errs []Error
	if image != "" {
		if result, found := in.Images[image]; found && result.Err != nil {
			unresolved := fmt.Errorf("%w: %s: %w", ErrImageUnresolved, image, result.Err)
			errs = append(errs, Error{Service: name, Path: pathImage, Err: unresolved})
		}
	}
	return errs
}

// withEnabled adds the enabled change of a service or job that does not run here. A bucket or
// volume has no enabled change.
func withEnabled(current Service, desired State, changes []Change) []Change {
	if current.Running() || desired.Stores() {
		return changes
	}
	changes = append(changes, enabledChange)
	slices.SortFunc(changes, func(a, b Change) int {
		return strings.Compare(a.Path, b.Path)
	})
	return changes
}

// stopsRunningRegion reports whether the desired regions leave out a region where the service
// runs, which stops that region's deployment. A bucket or volume never changes region.
func stopsRunningRegion(current Service, desired State) bool {
	if desired.Stores() {
		return false
	}
	for _, region := range current.RunningRegions {
		if _, kept := desired.Regions[region]; !kept {
			return true
		}
	}
	return false
}

func needsBuild(current Service, desired State) bool {
	if !desired.builds() {
		return false
	}
	if !current.Built {
		return true
	}
	return current.State.buildSource() != desired.buildSource()
}

func pinnedImage(image string, images map[string]ImageResult) (string, error) {
	if image == "" {
		return "", nil
	}
	result, found := images[image]
	if !found {
		return "", fmt.Errorf("%w: %s", ErrImageNotResolved, image)
	}
	return result.Pinned, nil
}

func Update(current Service, desired State) Operation {
	warnings := bucketWarnings(current.State.Bucket, desired.Bucket)
	destructive := len(warnings) > 0 || stopsRunningRegion(current, desired)
	changes := withEnabled(current, desired, runningChanges(current, Diff(&current.State, &desired), desired))
	building := needsBuild(current, desired)
	leaves := leavesVolume(current.State.Mount, desired.Mount)
	if leaves {
		warnings, destructive = append(warnings, leaveWarning(current.State.Mount, desired.Mount)), true
	}
	deploys := building ||
		slices.ContainsFunc(changes, func(change Change) bool { return !RedeploysNothing(change.Path) })
	if stopsForVolume(current, desired, deploys) {
		warnings = append(warnings, locofile.VolumeOutageWarning)
	}
	return Operation{
		Kind:         KindUpdate,
		Service:      current.Name,
		Changes:      changes,
		Destructive:  destructive,
		NeedsDeploy:  building,
		Desired:      desired,
		Type:         current.Type,
		LeavesVolume: leaves,
		Warnings:     warnings,
	}
}

// runningChanges adds to changes each path where desired differs from what any live deployment of
// the service runs, so a file that matches the stored settings still rolls out over a region that
// runs others.
func runningChanges(current Service, changes []Change, desired State) []Change {
	known := make(map[string]bool, len(changes))
	for _, change := range changes {
		known[change.Path] = true
	}
	for _, running := range current.RunningStates {
		for _, change := range Diff(&running, &desired) {
			if !known[change.Path] {
				known[change.Path] = true
				changes = append(changes, change)
			}
		}
	}
	slices.SortFunc(changes, func(a, b Change) int { return strings.Compare(a.Path, b.Path) })
	return changes
}

// ValidateState checks a service's desired state; preview is the slug of the preview
// environment it runs in, whose domains take preview labels, or empty.
func ValidateState(name string, desired State, clusters []appdomain.Cluster, preview string) []Error {
	errs := validateDesired(name, desired)
	var targets []appdomain.Cluster
	for _, region := range slices.Sorted(maps.Keys(desired.Regions)) {
		if err := validateRegion(region, desired.Regions[region], clusters); err != nil {
			errs = append(errs, Error{Service: name, Path: pathRegions + "." + region, Err: err})
		}
		for _, cluster := range clusters {
			if cluster.Region == region {
				targets = append(targets, cluster)
				break
			}
		}
	}
	// A service in no region serves no hostname, so stopping it never depends on the domain's clusters.
	if len(desired.Regions) == 0 {
		return errs
	}
	for _, domain := range desired.Domains {
		if _, _, err := appdomain.Check(domain, clusters, targets, preview); err != nil {
			errs = append(errs, Error{Service: name, Path: pathDomains, Err: err})
		}
	}
	return errs
}

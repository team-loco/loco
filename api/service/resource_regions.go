package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/team-loco/loco/api/audit"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	"github.com/team-loco/loco/api/pkg/varref"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/rpcerr"
	"github.com/team-loco/loco/internal/workloadplatform"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

var (
	errPartialRegionEdit     = rpcerr.NewCoded(connect.CodeFailedPrecondition, "managed by loco.yaml; edit its partial")
	errResourceRevisionMoved = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the resource changed since it was loaded",
	)
	errRegionDoesNotExist = errors.New("no region has this code")
)

// regionFieldCPU names a region target's CPU in resource.updated.
const regionFieldCPU = "cpu"

// updateRegions saves a service's region targets in one environment, checked the same way whether
// or not the service has deployed there. Where the environment has a healthy placement, the edit
// also rolls out: added and changed regions start from the newest healthy deployment. Elsewhere the
// next deployment reads the saved targets. Either way, placements in removed regions stop. An update
// that also saves run settings leaves the rollout to them. revision is the environment
// configuration's revision before the same request saved a failure policy, which moves it.
func (s *ResourceServer) updateRegions(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	revision int64,
	req *resourcev1.UpdateResourceRequest,
) (map[string]audit.Change, error) {
	if res.Partial != nil {
		return nil, errPartialRegionEdit
	}
	environmentID, err := parseID("environment_id", req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	config, err := resourceEnvironment(ctx, qtx, res.ID, environmentID)
	if err != nil {
		return nil, err
	}
	if revision != req.GetRevision() {
		return nil, errResourceRevisionMoved
	}
	if res.Type == genDb.ResourceTypeJob {
		return nil, errJobRegions
	}
	if res.Type != genDb.ResourceTypeService {
		return nil, errOnlyServiceResources
	}
	env, err := qtx.GetEnvironmentByID(ctx, environmentID)
	if err != nil {
		return nil, fmt.Errorf("get environment: %w", err)
	}
	defaults := s.defaults
	if defaults.TargetPlatform, err = s.environmentPlatform(ctx, qtx, res, env.ID); err != nil {
		return nil, err
	}
	live, err := listLiveDeploymentsForEnvironment(ctx, qtx, res.ID, env.ID)
	if err != nil {
		return nil, err
	}
	sortHealthyFirst(live)
	domains, err := qtx.ListResourceDomains(ctx, res.ID)
	if err != nil {
		return nil, fmt.Errorf("list resource domains: %w", err)
	}
	var envDomains []genDb.ResourceDomain
	for _, domain := range domains {
		if domain.EnvironmentID == env.ID {
			envDomains = append(envDomains, domain)
		}
	}
	stored, err := liveState(ctx, qtx, s.defaults, res, config, envDomains, nil, nil)
	if err != nil {
		return nil, err
	}
	desired := stored
	targets := req.GetRegions().GetTargets()
	if desired.Regions, err = s.desiredRegions(targets); err != nil {
		return nil, err
	}
	if checkErr := s.checkRegions(
		ctx, qtx, res.Slug, previewSlugOf(env), desired, targets, defaults.TargetPlatform,
	); checkErr != nil {
		return nil, checkErr
	}
	storedSpec, err := converter.DeserializeResourceSpec(config.Spec, res.Type)
	if err != nil {
		return nil, fmt.Errorf("resource environment spec: %w", err)
	}
	if saveErr := saveRegionTargets(ctx, qtx, res, config, storedSpec.GetService(), targets); saveErr != nil {
		return nil, saveErr
	}

	organizationID, counts, err := workspaceLimits(ctx, qtx, s.counts, res.WorkspaceID)
	if err != nil {
		return nil, err
	}
	a := newRegionApplier(env, organizationID, counts, defaults, s.clusterSilentAfter, res, live)
	if stopErr := a.stopRemovedRegions(ctx, qtx, res, desired.Regions); stopErr != nil {
		return nil, stopErr
	}
	if req.GetRun() == nil && slices.ContainsFunc(live, healthyPlacement) {
		if rolloutErr := s.rollOutRegions(ctx, qtx, a, res, config, envDomains, desired.Regions); rolloutErr != nil {
			return nil, rolloutErr
		}
	}
	return regionTargetChanges(storedSpec.GetService().GetRegions(), targets), nil
}

// environmentPlatform is the platform of the resource's newest deployment in the environment, live
// or not, or the install's default when it has none there.
func (s *ResourceServer) environmentPlatform(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	environmentID uuid.UUID,
) (workloadplatform.Platform, error) {
	latest, err := qtx.ListLatestResourceDeployments(ctx, res.ID)
	if err != nil {
		return "", fmt.Errorf("list resource deployments: %w", err)
	}
	index := slices.IndexFunc(latest, func(d genDb.Deployment) bool { return d.EnvironmentID == environmentID })
	if index < 0 {
		return s.defaults.TargetPlatform, nil
	}
	newest, err := converter.StoredDeploymentSpec(latest[index], res.Type)
	if err != nil {
		return "", fmt.Errorf("decode deployment %s: %w", latest[index].ID, err)
	}
	return workloadplatform.Platform(deploymentPlatform(newest)), nil
}

// sortHealthyFirst puts the newest healthy deployment first: added regions start from it.
func sortHealthyFirst(live []liveDeployment) {
	slices.SortStableFunc(live, func(a, b liveDeployment) int {
		switch {
		case healthyPlacement(a) == healthyPlacement(b):
			return 0
		case healthyPlacement(a):
			return -1
		default:
			return 1
		}
	})
}

// healthyPlacement reports whether a placement still serves or rolls out.
func healthyPlacement(placement liveDeployment) bool {
	return slices.Contains(placementLiveStatuses, placement.PlacementStatus)
}

// newRegionApplier returns the applier of a region edit: the resource's live placements in the
// environment, healthy first, and the variables and commit of the first, which added regions run.
func newRegionApplier(
	env genDb.Environment,
	organizationID uuid.UUID,
	counts limits.Effective,
	defaults servicedefaults.Defaults,
	silentAfter time.Duration,
	res genDb.Resource,
	live []liveDeployment,
) *applier {
	a := newApplier(env, organizationID, counts, defaults, silentAfter)
	a.live = liveEnvironment{
		resources:   map[string]genDb.Resource{res.Slug: res},
		deployments: map[uuid.UUID][]liveDeployment{res.ID: live},
	}
	a.scaling = true
	if len(live) == 0 {
		return a
	}
	a.resolved = map[string]varref.Resolved{res.Slug: storedResolution(live[0].Deployment)}
	if sha := live[0].CommitSha; sha != nil {
		a.commit = &deploymentv1.SourceCommit{Sha: *sha, Dirty: live[0].CommitDirty}
	}
	return a
}

// checkRegions refuses an edit whose enabled regions break a rule the next deployment would, or
// whose disabled targets name a region that does not exist or carry a size no deployment could use.
func (s *ResourceServer) checkRegions(
	ctx context.Context,
	qtx *genDb.Queries,
	service, preview string,
	desired configplan.State,
	targets map[string]*resourcev1.RegionTarget,
	platform workloadplatform.Platform,
) error {
	clusters, err := eligibleClusters(ctx, qtx, s.clusterSilentAfter, platform)
	if err != nil {
		return err
	}
	errs := configplan.ValidateState(service, desired, regionClusters(clusters), preview)
	for _, region := range slices.Sorted(maps.Keys(targets)) {
		if targets[region].GetEnabled() {
			continue
		}
		problems, checkErr := s.disabledTargetProblems(ctx, qtx, region, targets[region])
		if checkErr != nil {
			return checkErr
		}
		for _, problem := range problems {
			errs = append(errs, configplan.Error{Service: service, Path: "regions." + region, Err: problem})
		}
	}
	if len(errs) == 0 {
		return nil
	}
	reasons := make([]error, 0, len(errs))
	for _, planErr := range errs {
		reasons = append(reasons, planErr.Err)
	}
	return applyRefused(errors.Join(reasons...), &planv1.ApplyRefusal{Errors: planErrorsToProto(errs)})
}

// disabledTargetProblems are the rules a disabled target breaks: its region must exist, and its
// size, with the defaults filled in, must pass the checks an enabled one does.
func (s *ResourceServer) disabledTargetProblems(
	ctx context.Context,
	qtx *genDb.Queries,
	region string,
	target *resourcev1.RegionTarget,
) ([]error, error) {
	var problems []error
	exists, err := qtx.RegionExists(ctx, region)
	if err != nil {
		return nil, fmt.Errorf("check region %s: %w", region, err)
	}
	if !exists {
		problems = append(problems, fmt.Errorf("%w: %s", errRegionDoesNotExist, region))
	}
	if sizeErr := configplan.ValidateSize(filledRegion(s.defaults.Fill(target, nil))); sizeErr != nil {
		problems = append(problems, sizeErr)
	}
	return problems, nil
}

// saveRegionTargets stores the targets as the environment's whole region map and keeps every other
// field of its configuration.
func saveRegionTargets(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	config genDb.ResourceEnvironment,
	stored *resourcev1.ServiceSpec,
	targets map[string]*resourcev1.RegionTarget,
) error {
	spec := proto.CloneOf(stored)
	spec.Regions = targets
	data, err := protojson.Marshal(spec)
	if err != nil {
		return fmt.Errorf("marshal resource spec: %w", err)
	}
	if _, err = qtx.UpdateResourceEnvironmentSpec(ctx, genDb.UpdateResourceEnvironmentSpecParams{
		ResourceID: res.ID, EnvironmentID: config.EnvironmentID, Spec: data,
	}); err != nil {
		return fmt.Errorf("save resource regions: %w", err)
	}
	return nil
}

// rollOutRegions deploys the first of the applier's live placements, the newest healthy one, to
// each region the edit adds or changes.
func (s *ResourceServer) rollOutRegions(
	ctx context.Context,
	qtx *genDb.Queries,
	a *applier,
	res genDb.Resource,
	config genDb.ResourceEnvironment,
	envDomains []genDb.ResourceDomain,
	regions map[string]configplan.Region,
) error {
	live := a.live.deployments[res.ID]
	current, err := liveState(ctx, qtx, s.defaults, res, config, envDomains, live, nil)
	if err != nil {
		return err
	}
	// A region edit is no request to run anything new: the added regions run what the newest
	// healthy deployment runs, with its resolved variables and its buckets' current keys, even where
	// the stored settings differ.
	snapshot, err := converter.StoredDeploymentSpec(live[0].Deployment, res.Type)
	if err != nil {
		return fmt.Errorf("decode deployment %s: %w", live[0].ID, err)
	}
	if err = setRunState(ctx, qtx, &current, snapshotRun(snapshot.GetService()), nil); err != nil {
		return err
	}
	next := current
	next.Regions = regions
	affected := affectedRegions(live, configplan.Diff(&current, &next), slices.Sorted(maps.Keys(regions)))
	if len(affected) == 0 {
		return nil
	}
	a.resolved[res.Slug], err = withCurrentBucketKeys(ctx, qtx, config.EnvironmentID, a.resolved[res.Slug])
	if err != nil {
		return err
	}
	return a.deploy(ctx, qtx, res, next, affected)
}

// regionTargetChanges is each region target field the edit changes, disabled targets included, as
// resource.updated records it.
func regionTargetChanges(before, after map[string]*resourcev1.RegionTarget) map[string]audit.Change {
	beforeFields, afterFields := regionTargetFields(before), regionTargetFields(after)
	changes := map[string]audit.Change{}
	for path, value := range afterFields {
		if beforeFields[path] != value {
			changes[path] = audit.Change{Before: beforeFields[path], After: value}
		}
	}
	for path, value := range beforeFields {
		if _, kept := afterFields[path]; !kept {
			changes[path] = audit.Change{Before: value, After: ""}
		}
	}
	return changes
}

// regionTargetFields flattens region targets to the paths resource.updated names, leaving out
// fields a target does not set.
func regionTargetFields(targets map[string]*resourcev1.RegionTarget) map[string]string {
	fields := map[string]string{}
	for name, target := range targets {
		prefix := "regions." + name + "."
		values := map[string]string{
			pathEnabled:    strconv.FormatBool(target.GetEnabled()),
			regionFieldCPU: target.GetCpu(),
			"memory":       target.GetMemory(),
			"replicas.min": formatReplicas(target.GetMinReplicas()),
			"replicas.max": formatReplicas(target.GetMaxReplicas()),
		}
		if scalers := target.GetScalers(); scalers != nil {
			values["autoscaling.enabled"] = strconv.FormatBool(scalers.GetEnabled())
			if scalers.CpuTarget != nil {
				values["autoscaling.cpuTarget"] = strconv.Itoa(int(scalers.GetCpuTarget()))
			}
		}
		for field, value := range values {
			if value != "" {
				fields[prefix+field] = value
			}
		}
	}
	return fields
}

func formatReplicas(replicas int32) string {
	if replicas == 0 {
		return ""
	}
	return strconv.Itoa(int(replicas))
}

func (s *ResourceServer) desiredRegions(
	targets map[string]*resourcev1.RegionTarget,
) (map[string]configplan.Region, error) {
	regions := make(map[string]configplan.Region, len(targets))
	for name, target := range targets {
		size := s.defaults.Fill(target, nil)
		if sizeErr := validateSize(size.CPU, size.Memory); sizeErr != nil {
			return nil, &invalidInputError{public: publicInvalidRequest, err: sizeErr}
		}
		if !target.GetEnabled() {
			continue
		}
		regions[name] = filledRegion(size)
	}
	return regions, nil
}

// filledRegion is a region target as a deployment would run it, with the defaults filled in.
func filledRegion(size servicedefaults.Resources) configplan.Region {
	return configplan.Region{
		CPU: size.CPU, Memory: size.Memory, MinReplicas: size.MinReplicas, MaxReplicas: size.MaxReplicas,
		Autoscaling: liveAutoscaling(size.Scalers),
	}
}

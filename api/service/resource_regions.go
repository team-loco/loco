package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/team-loco/loco/api/audit"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/converter"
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

// updateRegions saves a service's region targets in one environment, checked the same way whether
// or not the service has deployed there. Where the environment has a healthy placement, the edit
// also rolls out: added and changed regions start from the newest healthy deployment. Elsewhere the
// next deployment reads the saved targets. Either way, placements in removed regions stop.
func (s *ResourceServer) updateRegions(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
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
	if config.Revision != req.GetRevision() {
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
	healthy, unhealthy, err := environmentPlacements(ctx, qtx, res.ID, env.ID)
	if err != nil {
		return nil, err
	}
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
	stored, err := liveState(ctx, qtx, s.defaults, res, config, envDomains, nil)
	if err != nil {
		return nil, err
	}
	desired := stored
	targets := req.GetRegions().GetTargets()
	if desired.Regions, err = s.desiredRegions(targets); err != nil {
		return nil, err
	}
	defaults := s.defaults
	if len(healthy) > 0 {
		template, templateErr := currentServiceSpec(healthy[0].Deployment, res.Type)
		if templateErr != nil {
			return nil, templateErr
		}
		defaults.TargetPlatform = workloadplatform.Platform(template.GetPlatform())
	}
	if checkErr := s.checkRegions(ctx, qtx, res.Slug, desired, targets, defaults.TargetPlatform); checkErr != nil {
		return nil, checkErr
	}
	if saveErr := saveRegionTargets(ctx, qtx, res, config, targets); saveErr != nil {
		return nil, saveErr
	}

	organizationID, counts, err := workspaceLimits(ctx, qtx, s.counts, res.WorkspaceID)
	if err != nil {
		return nil, err
	}
	a := newApplier(env, organizationID, counts, defaults, s.clusterSilentAfter)
	a.live = liveEnvironment{
		resources:      map[string]genDb.Resource{res.Slug: res},
		configurations: map[uuid.UUID]genDb.ResourceEnvironment{res.ID: config},
		// The newest healthy deployment comes first: added regions start from it.
		deployments: map[uuid.UUID][]liveDeployment{res.ID: slices.Concat(healthy, unhealthy)},
	}
	if stopErr := a.stopRemovedRegions(ctx, qtx, res, desired.Regions); stopErr != nil {
		return nil, stopErr
	}
	if len(healthy) > 0 {
		if rolloutErr := s.rollOutRegions(ctx, qtx, a, res, config, envDomains, desired.Regions); rolloutErr != nil {
			return nil, rolloutErr
		}
	}
	return planChanges(configplan.Operation{Changes: configplan.Diff(&stored, &desired)}), nil
}

// environmentPlacements splits the resource's live placements in the environment into healthy
// ones, whose status still serves or rolls out, and the rest, each newest deployment first.
func environmentPlacements(
	ctx context.Context,
	qtx *genDb.Queries,
	resourceID, environmentID uuid.UUID,
) ([]liveDeployment, []liveDeployment, error) {
	live, err := listLiveDeploymentsForEnvironment(ctx, qtx, resourceID, environmentID)
	if err != nil {
		return nil, nil, err
	}
	var healthy, unhealthy []liveDeployment
	for _, placement := range live {
		if slices.Contains(placementLiveStatuses, placement.PlacementStatus) {
			healthy = append(healthy, placement)
		} else {
			unhealthy = append(unhealthy, placement)
		}
	}
	return healthy, unhealthy, nil
}

// checkRegions refuses an edit whose enabled regions break a rule the next deployment would, or
// whose disabled targets name a region that does not exist.
func (s *ResourceServer) checkRegions(
	ctx context.Context,
	qtx *genDb.Queries,
	service string,
	desired configplan.State,
	targets map[string]*resourcev1.RegionTarget,
	platform workloadplatform.Platform,
) error {
	clusters, err := eligibleClusters(ctx, qtx, s.clusterSilentAfter, platform)
	if err != nil {
		return err
	}
	errs := configplan.ValidateState(service, desired, regionClusters(clusters))
	for _, region := range slices.Sorted(maps.Keys(targets)) {
		if targets[region].GetEnabled() {
			continue
		}
		exists, existsErr := qtx.RegionExists(ctx, region)
		if existsErr != nil {
			return fmt.Errorf("check region %s: %w", region, existsErr)
		}
		if !exists {
			errs = append(errs, configplan.Error{
				Service: service, Path: "regions." + region, Err: fmt.Errorf("%w: %s", errRegionDoesNotExist, region),
			})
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

// saveRegionTargets stores the targets as the environment's whole region map and keeps every other
// field of its configuration.
func saveRegionTargets(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	config genDb.ResourceEnvironment,
	targets map[string]*resourcev1.RegionTarget,
) error {
	stored, err := converter.DeserializeResourceSpec(config.Spec, res.Type)
	if err != nil {
		return fmt.Errorf("resource environment spec: %w", err)
	}
	spec := proto.CloneOf(stored.GetService())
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

// rollOutRegions deploys the newest healthy deployment, first in the applier's live placements,
// to each region the edit adds or changes.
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
	current, err := liveState(ctx, qtx, s.defaults, res, config, envDomains, live)
	if err != nil {
		return err
	}
	next := current
	next.Regions = regions
	affected := affectedRegions(live, configplan.Diff(&current, &next), slices.Sorted(maps.Keys(regions)))
	if len(affected) == 0 {
		return nil
	}
	template := live[0]
	a.resolved = map[string]varref.Resolved{res.Slug: storedResolution(template.Deployment)}
	if sha := template.CommitSha; sha != nil {
		a.commit = &deploymentv1.SourceCommit{Sha: *sha, Dirty: template.CommitDirty}
	}
	a.scaling = true
	return a.deploy(ctx, qtx, res, next, affected)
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
		regions[name] = configplan.Region{
			CPU:         target.GetCpu(),
			Memory:      target.GetMemory(),
			MinReplicas: target.GetMinReplicas(),
			MaxReplicas: target.GetMaxReplicas(),
			Autoscaling: liveAutoscaling(target.GetScalers()),
		}
	}
	return regions, nil
}

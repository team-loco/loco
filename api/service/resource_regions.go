package service

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/team-loco/loco/api/audit"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/appdomain"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/varref"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	planv1 "github.com/team-loco/loco/gen/go/loco/plan/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/rpcerr"
	"github.com/team-loco/loco/internal/workloadplatform"
)

var (
	errPartialRegionEdit     = rpcerr.NewCoded(connect.CodeFailedPrecondition, "managed by loco.yaml; edit its partial")
	errResourceRevisionMoved = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the resource changed since it was loaded",
	)
)

// updateRegions saves a service's regions in the environment and validates them the same way
// whether or not the service has deployed there. Once it has, the save also rolls the regions
// out from what runs, or last deployed, in the environment; before that, the next deployment
// reads the saved regions.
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
	runtime, active, err := environmentRuntime(ctx, qtx, res.ID, env.ID)
	if err != nil {
		return nil, err
	}
	domains, err := qtx.ListResourceDomains(ctx, res.ID)
	if err != nil {
		return nil, fmt.Errorf("list resource domains: %w", err)
	}
	organizationID, counts, err := workspaceLimits(ctx, qtx, s.counts, res.WorkspaceID)
	if err != nil {
		return nil, err
	}
	defaults := s.defaults
	var template *deploymentv1.ServiceDeploymentSpec
	if len(runtime) > 0 {
		template, err = currentServiceSpec(runtime[0].Deployment, res.Type)
		if err != nil {
			return nil, err
		}
		defaults.TargetPlatform = workloadplatform.Platform(template.GetPlatform())
	}
	var envDomains []genDb.ResourceDomain
	for _, domain := range domains {
		if domain.EnvironmentID == env.ID {
			envDomains = append(envDomains, domain)
		}
	}
	state, err := liveState(ctx, qtx, s.defaults, res, config, envDomains, runtime)
	if err != nil {
		return nil, err
	}
	current := configplan.Service{
		Name:           res.Slug,
		Built:          true,
		RunningRegions: deploymentRegions(active),
		State:          state,
	}
	if len(active) == 0 {
		current.State.Regions = map[string]configplan.Region{}
	}
	desired := state
	desired.Regions, err = s.desiredRegions(req.GetRegions().GetTargets())
	if err != nil {
		return nil, err
	}
	clusters, err := eligibleClusters(ctx, qtx, s.clusterSilentAfter, defaults.TargetPlatform)
	if err != nil {
		return nil, err
	}
	targets := regionClusters(clusters)
	errs := configplan.ValidateState(res.Slug, desired, targets)
	if len(desired.Regions) == 0 {
		noRegions := configplan.Error{Service: res.Slug, Path: configplan.PathRegions, Err: locofile.ErrNoRegions}
		errs = append(errs, noRegions)
	}
	if len(errs) > 0 {
		reasons := make([]error, 0, len(errs))
		for _, planErr := range errs {
			reasons = append(reasons, planErr.Err)
		}
		return nil, applyRefused(errors.Join(reasons...), &planv1.ApplyRefusal{Errors: planErrorsToProto(errs)})
	}
	a := newApplier(env, organizationID, counts, defaults, s.clusterSilentAfter)
	a.live = liveEnvironment{
		resources:      map[string]genDb.Resource{res.Slug: res},
		configurations: map[uuid.UUID]genDb.ResourceEnvironment{res.ID: config},
		deployments:    map[uuid.UUID][]liveDeployment{res.ID: active},
		domains:        map[uuid.UUID][]genDb.ResourceDomain{res.ID: envDomains},
	}
	a.appDomains = appdomain.Served(targets)
	a.regionTargets = req.GetRegions()
	// Without a deployment in the environment there is nothing to roll out from.
	a.provisioning = len(runtime) == 0
	if !a.provisioning {
		a.resolved = map[string]varref.Resolved{res.Slug: storedResolution(runtime[0].Deployment)}
		a.builds = map[string]*deploymentv1.BuildSource{}
		if len(active) == 0 && desired.Image == "" {
			a.builds[res.Slug] = template.GetBuild()
		}
		if sha := runtime[0].CommitSha; sha != nil {
			a.commit = &deploymentv1.SourceCommit{Sha: *sha, Dirty: runtime[0].CommitDirty}
		}
	}
	op := configplan.Update(current, desired)
	if applyErr := a.apply(ctx, qtx, op); applyErr != nil {
		return nil, applyErr
	}
	return planChanges(op), nil
}

// environmentRuntime is what a region rollout copies in the environment: the deployments live
// there, or with none live the newest deployment there in its first region. Both are empty when
// the service never deployed in the environment; deployments in other environments do not count.
func environmentRuntime(
	ctx context.Context,
	qtx *genDb.Queries,
	resourceID, environmentID uuid.UUID,
) ([]liveDeployment, []liveDeployment, error) {
	live, err := listLiveDeploymentsForResource(ctx, qtx, resourceID)
	if err != nil {
		return nil, nil, err
	}
	var active []liveDeployment
	for _, deployment := range live {
		if deployment.EnvironmentID == environmentID {
			active = append(active, deployment)
		}
	}
	// liveState reads the image, env and commit from its first deployment, which must be
	// what runs now.
	if len(active) > 0 {
		return active, active, nil
	}
	latest, err := qtx.ListLatestResourceDeployments(ctx, resourceID)
	if err != nil {
		return nil, nil, fmt.Errorf("list resource deployments: %w", err)
	}
	index := slices.IndexFunc(latest, func(d genDb.Deployment) bool { return d.EnvironmentID == environmentID })
	if index < 0 {
		return nil, nil, nil
	}
	placements, err := qtx.ListDeploymentPlacements(ctx, latest[index].ID)
	if err != nil {
		return nil, nil, fmt.Errorf("list deployment placements: %w", err)
	}
	return []liveDeployment{{
		Deployment: latest[index],
		ClusterID:  placements[0].ClusterID,
		Region:     placements[0].Region,
		Replicas:   placements[0].DesiredReplicas,
	}}, nil, nil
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

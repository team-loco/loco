package service

import (
	"context"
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
	"github.com/team-loco/loco/internal/rpcerr"
	"github.com/team-loco/loco/internal/workloadplatform"
)

var (
	errPartialRegionEdit     = rpcerr.NewCoded(connect.CodeFailedPrecondition, "managed by loco.yaml; edit its partial")
	errResourceRevisionMoved = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the resource changed since it was loaded",
	)
	errRegionTemplateMissing = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"deploy this resource before updating its regions",
	)
)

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
	latest, err := qtx.ListLatestResourceDeployments(ctx, res.ID)
	if err != nil {
		return nil, fmt.Errorf("list resource deployments: %w", err)
	}
	if len(latest) == 0 {
		return nil, errRegionTemplateMissing
	}
	live, err := listLiveDeploymentsForResource(ctx, qtx, res.ID)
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
	env, err := qtx.GetEnvironmentByID(ctx, environmentID)
	if err != nil {
		return nil, fmt.Errorf("get environment: %w", err)
	}

	index := slices.IndexFunc(latest, func(d genDb.Deployment) bool { return d.EnvironmentID == env.ID })
	if index < 0 {
		return nil, errRegionTemplateMissing
	}
	var active []liveDeployment
	for _, deployment := range live {
		if deployment.EnvironmentID == env.ID {
			active = append(active, deployment)
		}
	}
	// liveState reads the image, env and commit from its first deployment, which must be
	// what runs now; with no region live, the newest deployment.
	runtime := active
	if len(runtime) == 0 {
		placements, placementsErr := qtx.ListDeploymentPlacements(ctx, latest[index].ID)
		if placementsErr != nil {
			return nil, fmt.Errorf("list deployment placements: %w", placementsErr)
		}
		runtime = []liveDeployment{{
			Deployment: latest[index],
			ClusterID:  placements[0].ClusterID,
			Region:     placements[0].Region,
			Replicas:   placements[0].DesiredReplicas,
		}}
	}
	template, templateErr := currentServiceSpec(runtime[0].Deployment, res.Type)
	if templateErr != nil {
		return nil, templateErr
	}
	defaults := s.defaults
	defaults.TargetPlatform = workloadplatform.Platform(template.GetPlatform())
	var envDomains []genDb.ResourceDomain
	for _, domain := range domains {
		if domain.EnvironmentID == env.ID {
			envDomains = append(envDomains, domain)
		}
	}
	state, stateErr := liveState(ctx, qtx, s.defaults, res, config, envDomains, runtime)
	if stateErr != nil {
		return nil, stateErr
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
	clusters, clusterErr := eligibleClusters(
		ctx,
		qtx,
		s.clusterSilentAfter,
		defaults.TargetPlatform,
	)
	if clusterErr != nil {
		return nil, clusterErr
	}
	targets := regionClusters(clusters)
	if errs := configplan.ValidateState(res.Slug, desired, targets, isPreview(env)); len(errs) > 0 {
		return nil, applyRefused(errPlanHasErrors, &planv1.ApplyRefusal{Errors: planErrorsToProto(errs)})
	}
	builds := map[string]*deploymentv1.BuildSource{}
	if len(active) == 0 && desired.Image == "" {
		builds[res.Slug] = template.GetBuild()
	}
	var commit *deploymentv1.SourceCommit
	if sha := runtime[0].CommitSha; sha != nil {
		commit = &deploymentv1.SourceCommit{Sha: *sha, Dirty: runtime[0].CommitDirty}
	}
	a := newApplier(env, organizationID, counts, defaults, s.clusterSilentAfter)
	a.live = liveEnvironment{
		resources:      map[string]genDb.Resource{res.Slug: res},
		configurations: map[uuid.UUID]genDb.ResourceEnvironment{res.ID: config},
		deployments:    map[uuid.UUID][]liveDeployment{res.ID: active},
		domains:        map[uuid.UUID][]genDb.ResourceDomain{res.ID: envDomains},
	}
	a.resolved = map[string]varref.Resolved{res.Slug: storedResolution(runtime[0].Deployment)}
	a.builds = builds
	a.appDomains = appdomain.Served(targets)
	a.commit = commit
	a.regionTargets = req.GetRegions()
	op := configplan.Update(current, desired)
	if applyErr := a.apply(ctx, qtx, op); applyErr != nil {
		return nil, applyErr
	}
	return planChanges(op), nil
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

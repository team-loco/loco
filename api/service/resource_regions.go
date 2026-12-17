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

// updateRegions saves a service's regions in the environment, validated the same way whether or
// not the service runs there. Where it runs, the save also rolls the regions out from what runs.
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
	live, err := listLiveDeploymentsForResource(ctx, qtx, res.ID)
	if err != nil {
		return nil, err
	}
	var active []liveDeployment
	for _, deployment := range live {
		if deployment.EnvironmentID == env.ID {
			active = append(active, deployment)
		}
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
	if len(active) > 0 {
		template, templateErr := currentServiceSpec(active[0].Deployment, res.Type)
		if templateErr != nil {
			return nil, templateErr
		}
		defaults.TargetPlatform = workloadplatform.Platform(template.GetPlatform())
	}
	var envDomains []genDb.ResourceDomain
	for _, domain := range domains {
		if domain.EnvironmentID == env.ID {
			envDomains = append(envDomains, domain)
		}
	}
	// liveState reads the image, env and commit from the first live deployment.
	state, err := liveState(ctx, qtx, s.defaults, res, config, envDomains, active)
	if err != nil {
		return nil, err
	}
	current := configplan.Service{
		Name:           res.Slug,
		Built:          true,
		RunningRegions: deploymentRegions(active),
		State:          state,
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
	if errs := configplan.ValidateState(res.Slug, desired, targets); len(errs) > 0 {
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
	// With nothing running in the environment, the save is the whole edit and the next deployment
	// reads the saved regions.
	a.provisioning = len(active) == 0
	if !a.provisioning {
		a.resolved = map[string]varref.Resolved{res.Slug: storedResolution(active[0].Deployment)}
		if sha := active[0].CommitSha; sha != nil {
			a.commit = &deploymentv1.SourceCommit{Sha: *sha, Dirty: active[0].CommitDirty}
		}
	}
	op := configplan.Update(current, desired)
	if a.provisioning {
		// A save starts nothing, so it records no enabled change.
		op.Changes = slices.DeleteFunc(op.Changes, func(c configplan.Change) bool { return c.Path == pathEnabled })
	}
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

package service

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/converter"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

const (
	regionsPathPrefix = "regions."
	deployPathPrefix  = "deploy."
	pathEnabled       = "enabled"
)

func (a *applier) update(ctx context.Context, qtx *genDb.Queries, op configplan.Operation) error {
	res := a.live.resources[op.Service]
	if op.Desired.Bucket != nil {
		return a.updateBucket(ctx, qtx, res, op)
	}
	if stopsService(op) {
		return a.stop(ctx, qtx, res, op)
	}
	regions := slices.Sorted(maps.Keys(op.Desired.Regions))
	affected := affectedRegions(a.live.deployments[res.ID], op.Changes, regions)
	specJSON, err := a.updatedSpecJSON(res, op.Desired)
	if err != nil {
		return err
	}
	actionID := uuid.Must(uuid.NewV7())
	specParams := genDb.UpsertResourceEnvironmentParams{ResourceID: res.ID, EnvironmentID: a.env.ID,
		WorkspaceID: res.WorkspaceID, Spec: specJSON, SpecVersion: specVersion, PausedByAuditID: &actionID}
	if _, updateErr := qtx.UpsertResourceEnvironment(ctx, specParams); updateErr != nil {
		return fmt.Errorf("update resource spec: %w", updateErr)
	}
	if sourceErr := a.syncSource(ctx, qtx, res, op.Desired); sourceErr != nil {
		return sourceErr
	}
	if op.Desired.Job == nil {
		if deployErr := setDeployPolicy(ctx, qtx, res.ID, a.env.ID, op.Desired.Deploy); deployErr != nil {
			return deployErr
		}
	}
	if bumpErr := bumpEnvironmentRevision(ctx, qtx, a.env.ID); bumpErr != nil {
		return bumpErr
	}
	if domainErr := a.syncDomains(ctx, qtx, res.ID, op.Desired.Domains); domainErr != nil {
		return domainErr
	}
	if eventErr := audit.Record(ctx, qtx, audit.Action{
		ID:            actionID,
		Name:          audit.ResourceUpdated,
		EnvironmentID: new(a.env.ID),
		WorkspaceID:   new(res.WorkspaceID),
		Target:        audit.Target{Type: events.SubjectResource, ID: new(res.ID)},
		Changes:       planChanges(op),
		Data:          map[string]any{events.FieldPartial: a.partial, events.FieldPaths: changePaths(op)},
	}); eventErr != nil {
		return eventErr
	}
	if stopErr := a.stopRemovedRegions(ctx, qtx, res, op.Desired.Regions); stopErr != nil {
		return stopErr
	}
	if a.builds[res.Slug] != nil {
		affected = regions
	}
	if a.defersDeploy(op) {
		affected = nil
	}
	if len(affected) > 0 {
		if deployErr := a.deploy(ctx, qtx, res, op.Desired, affected); deployErr != nil {
			return deployErr
		}
	}
	if changesPause(op) {
		return rerenderJobPlacements(ctx, qtx, res, a.env.ID, a.defaults)
	}
	return nil
}

// updatedSpecJSON is the environment configuration an update writes: a job's as the file
// declares it, a service's merged with the regions it keeps.
func (a *applier) updatedSpecJSON(res genDb.Resource, desired configplan.State) ([]byte, error) {
	current, err := a.storedSpec(res)
	if err != nil {
		return nil, err
	}
	if desired.Job != nil {
		spec := jobSpecFor(desired)
		spec.Run = current.GetJob().GetRun()
		return deploymentSpecJSON(spec)
	}
	specJSON, err := protojson.Marshal(updatedSpec(current.GetService(), desired))
	if err != nil {
		return nil, fmt.Errorf("marshal resource spec: %w", err)
	}
	return specJSON, nil
}

// storedSpec is the resource's configuration in the environment when the apply started, empty
// where it had none.
func (a *applier) storedSpec(res genDb.Resource) (*resourcev1.ResourceSpec, error) {
	config, configured := a.live.configurations[res.ID]
	if !configured {
		return &resourcev1.ResourceSpec{}, nil
	}
	spec, err := converter.DeserializeResourceSpec(config.Spec, res.Type)
	if err != nil {
		return nil, fmt.Errorf("resource environment spec: %w", err)
	}
	return spec, nil
}

// storeUndeployedRuns stores the file's run settings for each service and job the operations
// created or updated without deploying it; a deployment stores its own.
func (a *applier) storeUndeployedRuns(
	ctx context.Context,
	qtx *genDb.Queries,
	operations []configplan.Operation,
) error {
	for _, op := range operations {
		configures := op.Kind == configplan.KindCreate || op.Kind == configplan.KindUpdate
		if !configures || op.Desired.Bucket != nil || a.deployed[op.Service] {
			continue
		}
		res := a.live.resources[op.Service]
		stored, err := a.storedSpec(res)
		if err != nil {
			return err
		}
		run := stateRun(op.Desired, storedRun(stored).GetBuild())
		if err = recordRunSettings(ctx, qtx, res.ID, a.env.ID, run); err != nil {
			return err
		}
	}
	return nil
}

// changesPause reports whether the operation pauses or resumes a job, which its placements
// carry without a new version.
func changesPause(op configplan.Operation) bool {
	return slices.ContainsFunc(
		op.Changes,
		func(change configplan.Change) bool { return change.Path == configplan.PathPaused },
	)
}

// updatedSpec is the resource spec an update stores.
func updatedSpec(current *resourcev1.ServiceSpec, desired configplan.State) *resourcev1.ServiceSpec {
	spec := serviceSpecFor(desired)
	spec.Run = current.GetRun()
	for name, target := range current.GetRegions() {
		if _, kept := spec.GetRegions()[name]; kept {
			continue
		}
		spec.Regions[name] = &resourcev1.RegionTarget{Cpu: target.GetCpu(), Memory: target.GetMemory()}
	}
	return spec
}

func stopsService(op configplan.Operation) bool {
	for _, change := range op.Changes {
		if change.Path == pathEnabled && change.After == "false" {
			return true
		}
	}
	return false
}

func (a *applier) stop(ctx context.Context, qtx *genDb.Queries, res genDb.Resource, op configplan.Operation) error {
	if stopErr := a.stopRemovedRegions(ctx, qtx, res, nil); stopErr != nil {
		return stopErr
	}
	return audit.Record(ctx, qtx, audit.Action{
		Name:          audit.ResourceUpdated,
		EnvironmentID: new(a.env.ID),
		WorkspaceID:   new(res.WorkspaceID),
		Target:        audit.Target{Type: events.SubjectResource, ID: new(res.ID)},
		Changes:       planChanges(op),
		Data:          map[string]any{events.FieldPartial: a.partial, events.FieldPaths: changePaths(op)},
	})
}

// planChanges is each configuration path the operation changes, with its value before and after.
func planChanges(op configplan.Operation) map[string]audit.Change {
	changes := make(map[string]audit.Change, len(op.Changes))
	for _, change := range op.Changes {
		changes[change.Path] = audit.Change{Before: change.Before, After: change.After}
	}
	return changes
}

func changePaths(op configplan.Operation) []string {
	paths := make([]string, 0, len(op.Changes))
	for _, change := range op.Changes {
		paths = append(paths, change.Path)
	}
	return paths
}

func (a *applier) stopRemovedRegions(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	desired map[string]configplan.Region,
) error {
	for _, deployment := range a.live.deployments[res.ID] {
		if _, kept := desired[deployment.Region]; kept {
			continue
		}
		if retireErr := retireDeployment(ctx, qtx, res, deployment); retireErr != nil {
			return retireErr
		}
		if bumpErr := bumpEnvironmentRevision(ctx, qtx, a.env.ID); bumpErr != nil {
			return bumpErr
		}
	}
	return nil
}

// affectedRegions are the regions an update redeploys: every region for a change outside the
// regions, else the changed regions and those the service does not run in yet.
func affectedRegions(live []liveDeployment, changes []configplan.Change, regions []string) []string {
	active := map[string]bool{}
	for _, deployment := range live {
		active[deployment.Region] = true
	}
	global := false
	changed := map[string]bool{}
	for _, change := range changes {
		if redeploysNothing(change.Path) {
			continue
		}
		rest, isRegion := strings.CutPrefix(change.Path, regionsPathPrefix)
		if !isRegion {
			global = true
			continue
		}
		region, _, _ := strings.Cut(rest, ".")
		changed[region] = true
	}
	var affected []string
	for _, region := range regions {
		if global || changed[region] || !active[region] {
			affected = append(affected, region)
		}
	}
	return affected
}

// redeploysNothing reports whether a change at path leaves the running deployments as they are.
func redeploysNothing(path string) bool {
	switch path {
	case configplan.PathPaused, configplan.PathAutoDeploy:
		return true
	}
	return strings.HasPrefix(path, deployPathPrefix)
}

// syncDomains makes a resource's domains in the environment the desired list.
func (a *applier) syncDomains(ctx context.Context, qtx *genDb.Queries, resourceID uuid.UUID, desired []string) error {
	live := a.live.domains[resourceID]
	for _, row := range live {
		if slices.Contains(desired, row.Domain) {
			continue
		}
		if deleteErr := qtx.DeleteResourceDomain(ctx, row.ID); deleteErr != nil {
			return fmt.Errorf("delete domain %s: %w", row.Domain, deleteErr)
		}
		if eventErr := audit.Record(ctx, qtx, audit.Action{
			Name:          audit.DomainDeleted,
			EnvironmentID: new(a.env.ID),
			WorkspaceID:   new(a.env.WorkspaceID),
			ResourceID:    new(resourceID),
			Target:        audit.Target{Type: events.SubjectDomain, ID: new(row.ID)},
			Data:          domainEventData(row.Domain, row.DomainSource, nil),
		}); eventErr != nil {
			return eventErr
		}
	}
	for _, domain := range desired {
		if slices.ContainsFunc(live, func(row genDb.ResourceDomain) bool { return row.Domain == domain }) {
			continue
		}
		if createErr := a.createDomain(ctx, qtx, resourceID, domain); createErr != nil {
			return createErr
		}
	}
	return nil
}

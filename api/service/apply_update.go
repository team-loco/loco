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
	pathEnabled       = "enabled"
)

func (a *applier) update(ctx context.Context, qtx *genDb.Queries, op configplan.Operation) error {
	res := a.live.resources[op.Service]
	if op.Desired.Stores() {
		return a.updateStorage(ctx, qtx, res, op)
	}
	if op.Disabled {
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
	if desired.Job != nil {
		return resourceSpecJSON(desired)
	}
	current := &resourcev1.ServiceSpec{}
	if config, configured := a.live.configurations[res.ID]; configured {
		currentSpec, err := converter.DeserializeResourceSpec(config.Spec, res.Type)
		if err != nil {
			return nil, fmt.Errorf("resource environment spec: %w", err)
		}
		current = currentSpec.GetService()
	}
	specJSON, err := protojson.Marshal(updatedSpec(current, desired))
	if err != nil {
		return nil, fmt.Errorf("marshal resource spec: %w", err)
	}
	return specJSON, nil
}

// storeUndeployedRuns stores the file's run settings for each service and job the operations
// created or updated without deploying it; a deployment stores its own.
func (a *applier) storeUndeployedRuns(
	ctx context.Context,
	qtx *genDb.Queries,
	operations []configplan.Operation,
) error {
	for _, op := range operations {
		if !declaresRun(op) || a.deployed[op.Service] {
			continue
		}
		res := a.live.resources[op.Service]
		stored, err := storedRun(ctx, qtx, res.ID, a.env.ID)
		if err != nil {
			return err
		}
		mount := a.mount(op.Desired)
		if a.provisioning {
			mount = stored.GetVolume()
		}
		if err = recordRunSettings(ctx, qtx, res.ID, a.env.ID, stateRun(op.Desired, stored, mount)); err != nil {
			return err
		}
	}
	return nil
}

// declaresRun reports whether the operation carries the file's run settings for a service or job: a
// create or update of one. Disabling a service in the environment declares none, so its stored
// settings stay for the apply that enables it again.
func declaresRun(op configplan.Operation) bool {
	if op.Kind != configplan.KindCreate && op.Kind != configplan.KindUpdate {
		return false
	}
	return !op.Desired.Stores() && !op.Disabled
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
	for name, target := range current.GetRegions() {
		if _, kept := spec.GetRegions()[name]; kept {
			continue
		}
		spec.Regions[name] = &resourcev1.RegionTarget{Cpu: target.GetCpu(), Memory: target.GetMemory()}
	}
	return spec
}

// stop removes a service or job the file turns off from its clusters, and takes the volume the operation
// leaves out of its settings.
func (a *applier) stop(ctx context.Context, qtx *genDb.Queries, res genDb.Resource, op configplan.Operation) error {
	if stopErr := a.stopRemovedRegions(ctx, qtx, res, nil); stopErr != nil {
		return stopErr
	}
	if op.LeavesVolume {
		run, err := storedRun(ctx, qtx, res.ID, a.env.ID)
		if err != nil {
			return err
		}
		run.Volume = nil
		if err = recordRunSettings(ctx, qtx, res.ID, a.env.ID, run); err != nil {
			return err
		}
		if err = bumpEnvironmentRevision(ctx, qtx, a.env.ID); err != nil {
			return err
		}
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
		if configplan.RedeploysNothing(change.Path) {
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

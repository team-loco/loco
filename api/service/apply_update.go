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
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/converter"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const (
	regionsPathPrefix = "regions."
	deployPathPrefix  = "deploy."
	pathEnabled       = "enabled"
)

func (a *applier) update(ctx context.Context, qtx *genDb.Queries, op configplan.Operation) error {
	res := a.live.resources[op.Service]
	if stopsService(op) {
		return a.stop(ctx, qtx, res, op)
	}
	regions := slices.Sorted(maps.Keys(op.Desired.Regions))
	affected := affectedRegions(a.live.deployments[res.ID], op.Changes, regions)
	specJSON, err := a.updatedSpecJSON(res, op.Desired)
	if err != nil {
		return err
	}
	specParams := genDb.UpsertResourceEnvironmentParams{ResourceID: res.ID, EnvironmentID: a.env.ID,
		WorkspaceID: res.WorkspaceID, Spec: specJSON, SpecVersion: specVersion}
	if _, updateErr := qtx.UpsertResourceEnvironment(ctx, specParams); updateErr != nil {
		return fmt.Errorf("update resource spec: %w", updateErr)
	}
	if op.Desired.Cron == nil {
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
	if op.NeedsDeploy && a.builds[res.Slug] == nil {
		affected = nil
	}
	if len(affected) > 0 {
		if deployErr := a.deploy(ctx, qtx, res, op.Desired, affected); deployErr != nil {
			return deployErr
		}
	}
	if changesPause(op) {
		return rerenderCronPlacements(ctx, qtx, res, a.env.ID, a.defaults)
	}
	return nil
}

// updatedSpecJSON is the environment configuration an update writes: a cron job's as the file
// declares it, a service's merged with the regions it keeps.
func (a *applier) updatedSpecJSON(res genDb.Resource, desired configplan.State) ([]byte, error) {
	if desired.Cron != nil {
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
	specJSON, err := protojson.Marshal(a.updatedSpec(current, desired))
	if err != nil {
		return nil, fmt.Errorf("marshal resource spec: %w", err)
	}
	return specJSON, nil
}

// changesPause reports whether the operation pauses or resumes a cron job, which its placements
// carry without a new version.
func changesPause(op configplan.Operation) bool {
	return slices.ContainsFunc(
		op.Changes,
		func(change configplan.Change) bool { return change.Path == configplan.PathPaused },
	)
}

// updatedSpec is the resource spec an update stores. A region edit replaces only the region map
// and keeps every other field as stored, instead of rebuilding them from the running deployments.
func (a *applier) updatedSpec(current *resourcev1.ServiceSpec, desired configplan.State) *resourcev1.ServiceSpec {
	if a.regionTargets != nil {
		spec := proto.CloneOf(current)
		spec.Regions = a.regionTargets.GetTargets()
		return spec
	}
	spec := serviceSpecFor(desired)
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
		if strings.HasPrefix(change.Path, deployPathPrefix) || change.Path == configplan.PathPaused {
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

// syncDomains makes a resource's domains the desired list, the first primary; events record each step's primary.
func (a *applier) syncDomains(ctx context.Context, qtx *genDb.Queries, resourceID uuid.UUID, desired []string) error {
	ids := make(map[string]uuid.UUID, len(desired))
	primary := ""
	for _, row := range a.live.domains[resourceID] {
		if slices.Contains(desired, row.Domain) {
			ids[row.Domain] = row.ID
		}
		if row.IsPrimary {
			primary = row.Domain
		}
	}
	if len(desired) > 0 && primary != desired[0] {
		if _, exists := ids[desired[0]]; exists {
			if promoteErr := a.setPrimaryDomain(ctx, qtx, resourceID, ids[desired[0]]); promoteErr != nil {
				return promoteErr
			}
			primary = desired[0]
		}
	}
	for _, row := range a.live.domains[resourceID] {
		if _, kept := ids[row.Domain]; kept {
			continue
		}
		if deleteErr := qtx.DeleteResourceDomain(ctx, row.ID); deleteErr != nil {
			return fmt.Errorf("delete domain %s: %w", row.Domain, deleteErr)
		}
		wasPrimary := row.Domain == primary
		if wasPrimary {
			primary = ""
		}
		if eventErr := audit.Record(ctx, qtx, audit.Action{
			Name:          audit.DomainDeleted,
			EnvironmentID: new(a.env.ID),
			WorkspaceID:   new(a.env.WorkspaceID),
			ResourceID:    new(resourceID),
			Target:        audit.Target{Type: events.SubjectDomain, ID: new(row.ID)},
			Data:          domainEventData(row.Domain, row.DomainSource, wasPrimary, nil),
		}); eventErr != nil {
			return eventErr
		}
	}
	missing := 0
	for _, domain := range desired {
		if _, exists := ids[domain]; !exists {
			missing++
		}
	}
	if missing > 0 {
		if limitErr := limits.DomainsPerResource.Check(a.counts, int64(len(ids)), int64(missing)); limitErr != nil {
			return limitErr
		}
	}
	for _, domain := range desired {
		if _, exists := ids[domain]; exists {
			continue
		}
		isPrimary := primary == "" && domain == desired[0]
		id, createErr := a.createDomain(ctx, qtx, resourceID, domain, isPrimary)
		if createErr != nil {
			return createErr
		}
		if isPrimary {
			primary = domain
		}
		ids[domain] = id
	}
	if len(desired) == 0 || primary == desired[0] {
		return nil
	}
	return a.setPrimaryDomain(ctx, qtx, resourceID, ids[desired[0]])
}

func (a *applier) setPrimaryDomain(ctx context.Context, qtx *genDb.Queries, resourceID, domainID uuid.UUID) error {
	clearParams := genDb.UpdateResourceDomainPrimaryParams{ResourceID: resourceID, EnvironmentID: a.env.ID}
	if clearErr := qtx.UpdateResourceDomainPrimary(ctx, clearParams); clearErr != nil {
		return fmt.Errorf("clear primary domain: %w", clearErr)
	}
	setParams := genDb.SetResourceDomainPrimaryParams{ID: domainID, ResourceID: resourceID, EnvironmentID: a.env.ID}
	if _, setErr := qtx.SetResourceDomainPrimary(ctx, setParams); setErr != nil {
		return fmt.Errorf("set primary domain: %w", setErr)
	}
	return audit.Record(ctx, qtx, audit.Action{
		Name:          audit.DomainUpdated,
		EnvironmentID: new(a.env.ID),
		WorkspaceID:   new(a.env.WorkspaceID),
		ResourceID:    new(resourceID),
		Target:        audit.Target{Type: events.SubjectDomain, ID: new(domainID)},
		Data:          map[string]any{events.FieldPrimary: true},
	})
}

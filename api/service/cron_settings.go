package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/audit"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// Cron settings fields in resource.updated.
const (
	fieldCronSchedule = "cron.schedule"
	fieldCronTimeZone = "cron.timeZone"
	fieldCronTimeout  = "cron.timeoutSeconds"
	fieldCronRetries  = "cron.retries"
	fieldCronPaused   = "cron.paused"
	fieldCronRegions  = "cron.regions"
)

// updateCronSettings replaces a cron job's settings in one environment and brings its placements
// in line: a region the settings drop stops running the job, and every other region runs the
// newest version with the new schedule and size.
func (s *ResourceServer) updateCronSettings(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	environmentID uuid.UUID,
	req *resourcev1.UpdateResourceRequest,
	actionID uuid.UUID,
) (map[string]audit.Change, error) {
	if res.Type != genDb.ResourceTypeCron {
		return nil, errNotCron
	}
	if res.Partial != nil {
		return nil, errPartialRegionEdit
	}
	config, err := resourceEnvironment(ctx, qtx, res.ID, environmentID)
	if err != nil {
		return nil, err
	}
	if config.Revision != req.GetRevision() {
		return nil, errResourceRevisionMoved
	}
	desired := req.GetCron()
	if err = validateCronSpec(desired, s.defaults); err != nil {
		return nil, err
	}
	before, err := converter.DeserializeResourceSpec(config.Spec, res.Type)
	if err != nil {
		return nil, fmt.Errorf("decode cron configuration: %w", err)
	}
	if err = saveCronSettings(ctx, qtx, res.ID, environmentID, desired, &actionID); err != nil {
		return nil, err
	}
	if desired.GetPaused() && !before.GetCron().GetPaused() {
		if err = qtx.CancelQueuedCronRuns(ctx, genDb.CancelQueuedCronRunsParams{
			ResourceID: res.ID, EnvironmentID: environmentID, CanceledByAuditID: &actionID,
		}); err != nil {
			return nil, fmt.Errorf("cancel queued runs: %w", err)
		}
	}
	if err = s.applyCronSettings(ctx, qtx, res, environmentID, desired, actionID); err != nil {
		return nil, err
	}
	if err = rerenderCronPlacements(ctx, qtx, res, environmentID, s.defaults); err != nil {
		return nil, err
	}
	return cronSettingsChanges(before.GetCron(), desired)
}

// applyCronSettings stops the job in the live regions the settings drop, records a new version of
// each other live version the settings change, and places the newest version in the regions the
// settings add.
func (s *ResourceServer) applyCronSettings(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	environmentID uuid.UUID,
	desired *resourcev1.CronSpec,
	actionID uuid.UUID,
) error {
	live, err := placedCronVersions(ctx, qtx, res.ID, environmentID)
	if err != nil {
		return err
	}
	running := map[string]bool{}
	var plans []regionRedeploy
	groups := map[uuid.UUID][]liveDeployment{}
	var order []uuid.UUID
	for _, region := range live {
		running[region.Region] = true
		if !desired.GetRegions()[region.Region].GetEnabled() {
			if retireErr := retireDeployment(ctx, qtx, res, region); retireErr != nil {
				return retireErr
			}
			continue
		}
		if _, seen := groups[region.ID]; !seen {
			order = append(order, region.ID)
		}
		groups[region.ID] = append(groups[region.ID], region)
	}
	for _, id := range order {
		plan, changed, planErr := s.cronSettingsPlan(desired, groups[id], res.Type)
		if planErr != nil {
			return planErr
		}
		if changed {
			plans = append(plans, plan)
		}
	}
	added, err := s.addedCronRegions(ctx, qtx, res, environmentID, desired, running)
	if err != nil {
		return err
	}
	if added != nil {
		plans = append(plans, *added)
	}
	if len(plans) == 0 {
		return nil
	}
	return s.redeployRegions(ctx, qtx, res, environmentID, plans, actionID)
}

// placedCronVersions lists each region of the environment with the version its placement holds.
func placedCronVersions(
	ctx context.Context,
	qtx *genDb.Queries,
	resourceID, environmentID uuid.UUID,
) ([]liveDeployment, error) {
	placements, err := qtx.ListResourceEnvironmentPlacements(ctx, genDb.ListResourceEnvironmentPlacementsParams{
		ResourceID: resourceID, EnvironmentID: environmentID,
	})
	if err != nil {
		return nil, fmt.Errorf("list cron placements: %w", err)
	}
	placed := make([]liveDeployment, 0, len(placements))
	for _, placement := range placements {
		if placement.DeploymentID == nil {
			continue
		}
		deployment, getErr := qtx.GetDeploymentByID(ctx, *placement.DeploymentID)
		if getErr != nil {
			return nil, fmt.Errorf("get placed deployment: %w", getErr)
		}
		placed = append(
			placed,
			liveDeployment{Deployment: deployment, ClusterID: placement.ClusterID, Region: placement.Region},
		)
	}
	return placed, nil
}

// cronSettingsPlan is the copy of a live version that runs with the settings in its regions, and
// whether it differs from the version.
func (s *ResourceServer) cronSettingsPlan(
	desired *resourcev1.CronSpec,
	source []liveDeployment,
	resourceType genDb.ResourceType,
) (regionRedeploy, bool, error) {
	spec, err := converter.DeserializeDeploymentSpec(source[0].Spec, resourceType)
	if err != nil {
		return regionRedeploy{}, false, fmt.Errorf("decode deployment %s: %w", source[0].ID, err)
	}
	regions := make([]string, 0, len(source))
	for _, region := range source {
		regions = append(regions, region.Region)
	}
	next, err := cronVersionWithSettings(spec.GetCron(), desired, regions, s.defaults)
	if err != nil {
		return regionRedeploy{}, false, err
	}
	current := proto.CloneOf(spec.GetCron())
	for region := range current.GetRegions() {
		if _, kept := next.GetRegions()[region]; !kept {
			delete(current.GetRegions(), region)
		}
	}
	return regionRedeploy{source: source, cron: next}, !proto.Equal(current, next), nil
}

// addedCronRegions is a copy of the environment's newest version for the enabled regions no live
// version runs, or nil when there are none or nothing was deployed yet.
func (s *ResourceServer) addedCronRegions(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	environmentID uuid.UUID,
	desired *resourcev1.CronSpec,
	running map[string]bool,
) (*regionRedeploy, error) {
	newest, err := qtx.GetLatestEnvironmentDeployment(ctx, genDb.GetLatestEnvironmentDeploymentParams{
		ResourceID: res.ID, EnvironmentID: environmentID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get newest cron version: %w", err)
	}
	var source []liveDeployment
	var regions []string
	for _, region := range enabledRegions(desired.GetRegions()) {
		if !running[region] {
			source = append(source, liveDeployment{Deployment: newest, Region: region})
			regions = append(regions, region)
		}
	}
	if len(source) == 0 {
		return nil, nil
	}
	spec, err := converter.DeserializeDeploymentSpec(newest.Spec, res.Type)
	if err != nil {
		return nil, fmt.Errorf("decode deployment %s: %w", newest.ID, err)
	}
	next, err := cronVersionWithSettings(spec.GetCron(), desired, regions, s.defaults)
	if err != nil {
		return nil, err
	}
	return &regionRedeploy{source: source, cron: next}, nil
}

// cronVersionWithSettings is version's container run with the settings in the regions.
func cronVersionWithSettings(
	version *deploymentv1.CronDeploymentSpec,
	settings *resourcev1.CronSpec,
	regions []string,
	defaults servicedefaults.Defaults,
) (*deploymentv1.CronDeploymentSpec, error) {
	container := proto.CloneOf(version)
	container.Regions = nil
	container.Schedule, container.TimeZone = "", ""
	container.TimeoutSeconds, container.Retries = nil, nil
	return converter.MergeCronDeploymentSpec(settings, container, regions, defaults)
}

// cronSettingsChanges pairs each cron setting the update changes with its value before.
func cronSettingsChanges(before, after *resourcev1.CronSpec) (map[string]audit.Change, error) {
	regions := func(spec *resourcev1.CronSpec) (string, error) {
		data, err := protojson.Marshal(&resourcev1.CronSpec{Regions: spec.GetRegions()})
		return string(data), err
	}
	beforeRegions, err := regions(before)
	if err != nil {
		return nil, fmt.Errorf("marshal cron regions: %w", err)
	}
	afterRegions, err := regions(after)
	if err != nil {
		return nil, fmt.Errorf("marshal cron regions: %w", err)
	}
	return audit.Diff(
		map[string]any{
			fieldCronSchedule: before.GetSchedule(), fieldCronTimeZone: before.GetTimeZone(),
			fieldCronTimeout: before.GetTimeoutSeconds(), fieldCronRetries: before.GetRetries(),
			fieldCronPaused: before.GetPaused(), fieldCronRegions: beforeRegions,
		},
		map[string]any{
			fieldCronSchedule: after.GetSchedule(), fieldCronTimeZone: after.GetTimeZone(),
			fieldCronTimeout: after.GetTimeoutSeconds(), fieldCronRetries: after.GetRetries(),
			fieldCronPaused: after.GetPaused(), fieldCronRegions: afterRegions,
		},
	), nil
}

// saveCronSettings stores a cron job's settings in one environment; pausedBy is the action that
// pauses the job, when the settings do.
func saveCronSettings(
	ctx context.Context,
	qtx *genDb.Queries,
	resourceID, environmentID uuid.UUID,
	spec *resourcev1.CronSpec,
	pausedBy *uuid.UUID,
) error {
	data, err := protojson.Marshal(spec)
	if err != nil {
		return fmt.Errorf("marshal cron configuration: %w", err)
	}
	if _, err = qtx.UpdateResourceEnvironmentSpec(ctx, genDb.UpdateResourceEnvironmentSpecParams{
		ResourceID: resourceID, EnvironmentID: environmentID, Spec: data, PausedByAuditID: pausedBy,
	}); err != nil {
		return fmt.Errorf("save cron configuration: %w", err)
	}
	return nil
}

// recordCronVersionSettings writes a cron version's schedule, time zone, timeout, retries and
// region sizes into the environment's stored settings, so they always describe the newest version.
func recordCronVersionSettings(
	ctx context.Context,
	qtx *genDb.Queries,
	config genDb.ResourceEnvironment,
	version *deploymentv1.CronDeploymentSpec,
) error {
	stored, err := converter.DeserializeResourceSpec(config.Spec, genDb.ResourceTypeCron)
	if err != nil {
		return fmt.Errorf("decode cron configuration: %w", err)
	}
	settings := stored.GetCron()
	settings.Schedule = version.GetSchedule()
	settings.TimeZone = version.GetTimeZone()
	settings.TimeoutSeconds = version.TimeoutSeconds
	settings.Retries = version.Retries
	if settings.Regions == nil {
		settings.Regions = map[string]*resourcev1.RegionTarget{}
	}
	for region, target := range version.GetRegions() {
		settings.Regions[region] = &resourcev1.RegionTarget{
			Enabled: true,
			Cpu:     target.GetCpu(),
			Memory:  target.GetMemory(),
		}
	}
	return saveCronSettings(ctx, qtx, config.ResourceID, config.EnvironmentID, settings, nil)
}

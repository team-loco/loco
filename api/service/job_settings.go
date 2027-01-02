package service

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/audit"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	"github.com/team-loco/loco/api/pkg/varref"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/regiontarget"
	"github.com/team-loco/loco/internal/workloadplatform"
)

// Job settings fields in resource.updated.
const (
	fieldJobSchedule = "job.schedule"
	fieldJobTimeZone = "job.timeZone"
	fieldJobTimeout  = "job.timeoutSeconds"
	fieldJobRetries  = "job.retries"
	fieldJobPaused   = "job.paused"
	fieldJobRegions  = "job.regions"
)

// updateJobSettings replaces a job's settings in one environment and brings its placements
// in line: a region the settings drop stops running the job, and every other region runs the
// newest version with the new schedule and size. An update that also saves run settings leaves the
// new version to them.
func (s *ResourceServer) updateJobSettings(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	environmentID uuid.UUID,
	req *resourcev1.UpdateResourceRequest,
	actionID uuid.UUID,
) (map[string]audit.Change, error) {
	if res.Type != genDb.ResourceTypeJob {
		return nil, errNotJob
	}
	if res.Partial != nil {
		return nil, errPartialRegionEdit
	}
	if err := lockResource(ctx, qtx, res.ID); err != nil {
		return nil, err
	}
	config, err := resourceEnvironment(ctx, qtx, res.ID, environmentID)
	if err != nil {
		return nil, err
	}
	if config.Revision != req.GetRevision() {
		return nil, errResourceRevisionMoved
	}
	desired := req.GetJob()
	if err = validateJobSpec(desired, s.defaults); err != nil {
		return nil, err
	}
	before, err := converter.DeserializeResourceSpec(config.Spec, res.Type)
	if err != nil {
		return nil, fmt.Errorf("decode job configuration: %w", err)
	}
	if err = saveJobSettings(ctx, qtx, res.ID, environmentID, desired, &actionID); err != nil {
		return nil, err
	}
	if desired.GetPaused() && !before.GetJob().GetPaused() {
		if err = qtx.CancelQueuedJobRuns(ctx, genDb.CancelQueuedJobRunsParams{
			ResourceID: res.ID, EnvironmentID: environmentID, CanceledByAuditID: &actionID,
		}); err != nil {
			return nil, fmt.Errorf("cancel queued runs: %w", err)
		}
	}
	if err = s.applyJobSettings(ctx, qtx, res, environmentID, req, actionID); err != nil {
		return nil, err
	}
	if err = rerenderJobPlacements(ctx, qtx, res, environmentID, s.defaults); err != nil {
		return nil, err
	}
	return jobSettingsChanges(before.GetJob(), desired)
}

// applyJobSettings stops the job in the regions the settings drop, records a new version of each
// placed or building version the settings change, and places the job in the regions the settings add.
// With run settings in the request it only stops the dropped regions.
func (s *ResourceServer) applyJobSettings(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	environmentID uuid.UUID,
	req *resourcev1.UpdateResourceRequest,
	actionID uuid.UUID,
) error {
	desired := req.GetJob()
	placed, err := placedJobVersions(ctx, qtx, res.ID, environmentID)
	if err != nil {
		return err
	}
	// Read before any region is retired.
	live, err := listLiveDeploymentsForEnvironment(ctx, qtx, res.ID, environmentID)
	if err != nil {
		return err
	}
	var building []liveDeployment
	for _, region := range live {
		if region.PlacementStatus == genDb.PlacementStatusPending {
			building = append(building, region)
		}
	}
	occupied := map[string]bool{}
	for _, region := range slices.Concat(placed, building) {
		occupied[region.Region] = true
		if desired.GetRegions()[region.Region].GetEnabled() {
			continue
		}
		if err = retireDeployment(ctx, qtx, res, region); err != nil {
			return err
		}
	}
	if req.GetRun() != nil {
		return nil
	}
	plans, err := s.jobSettingsPlans(desired, placed, nil, res.Type)
	if err != nil {
		return err
	}
	replaced := map[string]bool{}
	for i := range plans {
		for _, region := range plans[i].source {
			replaced[region.Region] = true
		}
		plans[i].building = inRegions(building, plans[i].source)
	}
	// A building version stays newer than the copy placed in its region.
	buildingPlans, err := s.jobSettingsPlans(desired, building, replaced, res.Type)
	if err != nil {
		return err
	}
	plans = append(plans, buildingPlans...)
	added, err := s.addedJobRegions(ctx, qtx, res, environmentID, desired, occupied, live)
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

// inRegions are the versions in the regions of others.
func inRegions(versions, others []liveDeployment) []liveDeployment {
	return slices.DeleteFunc(slices.Clone(versions), func(version liveDeployment) bool {
		return !slices.ContainsFunc(others, func(other liveDeployment) bool { return other.Region == version.Region })
	})
}

// placedJobVersions lists each region of the environment with the version its placement holds.
func placedJobVersions(
	ctx context.Context,
	qtx *genDb.Queries,
	resourceID, environmentID uuid.UUID,
) ([]liveDeployment, error) {
	placements, err := qtx.ListResourceEnvironmentPlacements(ctx, genDb.ListResourceEnvironmentPlacementsParams{
		ResourceID: resourceID, EnvironmentID: environmentID,
	})
	if err != nil {
		return nil, fmt.Errorf("list job placements: %w", err)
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

// jobSettingsPlans copies each version the settings change, or that holds a region in replaced, in the
// regions the settings keep.
func (s *ResourceServer) jobSettingsPlans(
	desired *resourcev1.JobSpec,
	versions []liveDeployment,
	replaced map[string]bool,
	resourceType genDb.ResourceType,
) ([]regionRedeploy, error) {
	groups := map[uuid.UUID][]liveDeployment{}
	var order []uuid.UUID
	for _, region := range versions {
		if !desired.GetRegions()[region.Region].GetEnabled() {
			continue
		}
		if _, seen := groups[region.ID]; !seen {
			order = append(order, region.ID)
		}
		groups[region.ID] = append(groups[region.ID], region)
	}
	var plans []regionRedeploy
	for _, id := range order {
		plan, changed, err := s.jobSettingsPlan(desired, groups[id], resourceType)
		if err != nil {
			return nil, err
		}
		beneath := slices.ContainsFunc(groups[id], func(region liveDeployment) bool { return replaced[region.Region] })
		if changed || beneath {
			plans = append(plans, plan)
		}
	}
	return plans, nil
}

// jobSettingsPlan is the copy of a version that runs with the settings in its regions, and
// whether it differs from the version.
func (s *ResourceServer) jobSettingsPlan(
	desired *resourcev1.JobSpec,
	source []liveDeployment,
	resourceType genDb.ResourceType,
) (regionRedeploy, bool, error) {
	spec, err := converter.StoredDeploymentSpec(source[0].Deployment, resourceType)
	if err != nil {
		return regionRedeploy{}, false, fmt.Errorf("decode deployment %s: %w", source[0].ID, err)
	}
	regions := make([]string, 0, len(source))
	for _, region := range source {
		regions = append(regions, region.Region)
	}
	next, err := jobVersionWithSettings(spec.GetJob(), desired, regions, s.defaults)
	if err != nil {
		return regionRedeploy{}, false, err
	}
	current := proto.CloneOf(spec.GetJob())
	for region := range current.GetRegions() {
		if _, kept := next.GetRegions()[region]; !kept {
			delete(current.GetRegions(), region)
		}
	}
	return regionRedeploy{source: source, job: next}, !proto.Equal(current, next), nil
}

// addedJobRegions places the job in the enabled regions no version runs or builds for, or returns nil when
// there are none or there is nothing to run. It copies the newest healthy version in live. Without
// one it runs the stored run settings.
func (s *ResourceServer) addedJobRegions(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	environmentID uuid.UUID,
	desired *resourcev1.JobSpec,
	occupied map[string]bool,
	live []liveDeployment,
) (*regionRedeploy, error) {
	var regions []string
	for _, region := range regiontarget.Enabled(desired.GetRegions()) {
		if !occupied[region] {
			regions = append(regions, region)
		}
	}
	if len(regions) == 0 {
		return nil, nil
	}
	var from genDb.Deployment
	// live is newest first.
	healthy := slices.IndexFunc(live, healthyPlacement)
	if healthy >= 0 {
		from = live[healthy].Deployment
	} else {
		var err error
		from, err = qtx.GetLatestEnvironmentDeployment(ctx, genDb.GetLatestEnvironmentDeploymentParams{
			ResourceID: res.ID, EnvironmentID: environmentID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("get newest job version: %w", err)
		}
	}
	spec, err := converter.StoredDeploymentSpec(from, res.Type)
	if err != nil {
		return nil, fmt.Errorf("decode deployment %s: %w", from.ID, err)
	}
	job := spec.GetJob()
	image := job.GetBuild().GetImage()
	var resolved *varref.Resolved
	if healthy < 0 {
		if resolved, err = s.useStoredRun(ctx, qtx, res, environmentID, job); err != nil || resolved == nil {
			return nil, err
		}
		// The commit describes the version's image.
		if job.GetBuild().GetImage() != image {
			from.CommitSha, from.CommitDirty = nil, false
		}
	}
	next, err := jobVersionWithSettings(job, desired, regions, s.defaults)
	if err != nil {
		return nil, err
	}
	source := make([]liveDeployment, 0, len(regions))
	for _, region := range regions {
		source = append(source, liveDeployment{Deployment: from, Region: region})
	}
	return &regionRedeploy{source: source, job: next, resolved: resolved}, nil
}

// useStoredRun sets job to run the stored run settings and resolves their variables. It returns nil
// when they name no build that can be deployed.
func (s *ResourceServer) useStoredRun(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	environmentID uuid.UUID,
	job *deploymentv1.JobDeploymentSpec,
) (*varref.Resolved, error) {
	run, err := storedRun(ctx, qtx, res.ID, environmentID)
	if err != nil {
		return nil, err
	}
	build := run.GetBuild()
	if build.GetType() == buildSourceTypeDockerfile {
		build, err = pinDockerfileBuild(ctx, qtx, res.ID, build, workloadplatform.Platform(job.GetPlatform()))
		if err == nil {
			err = lockPinnedBuildImage(ctx, qtx, build)
		}
		if unusableBuild(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
	}
	if build == nil {
		return nil, nil
	}
	resolved, err := s.deployments.resolveVariables(ctx, qtx, res, environmentID, varref.Target{}, run.GetEnv(), nil)
	if err != nil {
		return nil, err
	}
	copySameNamedFields(run, job)
	job.Build = build
	return &resolved, nil
}

// jobVersionWithSettings is version's container run with the settings in the regions.
func jobVersionWithSettings(
	version *deploymentv1.JobDeploymentSpec,
	settings *resourcev1.JobSpec,
	regions []string,
	defaults servicedefaults.Defaults,
) (*deploymentv1.JobDeploymentSpec, error) {
	container := proto.CloneOf(version)
	container.Regions = nil
	container.Schedule, container.TimeZone = nil, ""
	container.TimeoutSeconds, container.Retries = nil, nil
	return converter.MergeJobDeploymentSpec(settings, container, regions, defaults)
}

// jobSettingsChanges pairs each job setting the update changes with its value before.
func jobSettingsChanges(before, after *resourcev1.JobSpec) (map[string]audit.Change, error) {
	regions := func(spec *resourcev1.JobSpec) (string, error) {
		data, err := protojson.Marshal(&resourcev1.JobSpec{Regions: spec.GetRegions()})
		return string(data), err
	}
	beforeRegions, err := regions(before)
	if err != nil {
		return nil, fmt.Errorf("marshal job regions: %w", err)
	}
	afterRegions, err := regions(after)
	if err != nil {
		return nil, fmt.Errorf("marshal job regions: %w", err)
	}
	return audit.Diff(
		map[string]any{
			fieldJobSchedule: before.GetSchedule(), fieldJobTimeZone: before.GetTimeZone(),
			fieldJobTimeout: before.GetTimeoutSeconds(), fieldJobRetries: before.GetRetries(),
			fieldJobPaused: before.GetPaused(), fieldJobRegions: beforeRegions,
		},
		map[string]any{
			fieldJobSchedule: after.GetSchedule(), fieldJobTimeZone: after.GetTimeZone(),
			fieldJobTimeout: after.GetTimeoutSeconds(), fieldJobRetries: after.GetRetries(),
			fieldJobPaused: after.GetPaused(), fieldJobRegions: afterRegions,
		},
	), nil
}

// saveJobSettings stores a job's settings in one environment; pausedBy is the action that
// pauses the job, when the settings do.
func saveJobSettings(
	ctx context.Context,
	qtx *genDb.Queries,
	resourceID, environmentID uuid.UUID,
	spec *resourcev1.JobSpec,
	pausedBy *uuid.UUID,
) error {
	data, err := protojson.Marshal(spec)
	if err != nil {
		return fmt.Errorf("marshal job configuration: %w", err)
	}
	if _, err = qtx.UpdateResourceEnvironmentSpec(ctx, genDb.UpdateResourceEnvironmentSpecParams{
		ResourceID: resourceID, EnvironmentID: environmentID, Spec: data, PausedByAuditID: pausedBy,
	}); err != nil {
		return fmt.Errorf("save job configuration: %w", err)
	}
	return nil
}

// recordJobVersionSettings writes a job version's schedule, time zone, timeout, retries and
// region sizes into the environment's stored settings, so they always describe the newest version.
func recordJobVersionSettings(
	ctx context.Context,
	qtx *genDb.Queries,
	config genDb.ResourceEnvironment,
	version *deploymentv1.JobDeploymentSpec,
) error {
	stored, err := converter.DeserializeResourceSpec(config.Spec, genDb.ResourceTypeJob)
	if err != nil {
		return fmt.Errorf("decode job configuration: %w", err)
	}
	settings := stored.GetJob()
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
	return saveJobSettings(ctx, qtx, config.ResourceID, config.EnvironmentID, settings, nil)
}

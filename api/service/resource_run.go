package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/team-loco/loco/api/audit"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/varref"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/regiontarget"
	"github.com/team-loco/loco/internal/workloadplatform"
	"google.golang.org/protobuf/proto"
)

// pinRunBuild pins the image a run update saves, or the stored one it keeps, before the update's
// transaction: a public image resolves through its registry. It returns nil when neither names one.
// It returns nil for a kept image whose build is unusable: a save that names no image does not check it.
func (s *ResourceServer) pinRunBuild(
	ctx context.Context,
	resourceID uuid.UUID,
	req *resourcev1.UpdateResourceRequest,
) (*deploymentv1.BuildSource, error) {
	environmentID, err := parseID("environment_id", req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	res, err := s.queries.GetResourceByID(ctx, resourceID)
	if err != nil {
		return nil, fmt.Errorf("get resource: %w", err)
	}
	build := req.GetRun().GetBuild()
	if build == nil {
		stored, storedErr := storedRun(ctx, s.queries, resourceID, environmentID)
		if storedErr != nil {
			return nil, storedErr
		}
		build = stored.GetBuild()
	}
	if build == nil {
		return nil, nil
	}
	platform, err := s.environmentPlatform(ctx, genDb.New(s.db), res, environmentID)
	if err != nil {
		return nil, err
	}
	pinned, err := pinBuildSource(
		ctx, s.queries, s.deployments.resolver, s.deployments.registryHost, resourceID, build, platform,
	)
	if req.GetRun().GetBuild() == nil && unusableBuild(err) {
		return nil, nil
	}
	return pinned, err
}

// unusableBuild reports whether err refuses a build that can never be deployed.
func unusableBuild(err error) bool {
	return errors.Is(err, errBuildNotSucceeded) || errors.Is(err, errBuildImageDeleted) ||
		errors.Is(err, ErrBuildNotFound)
}

// runRollout is what a save of run settings rolls out: pinned, the image pinRunBuild pinned, in place
// of the deployments live before the update.
type runRollout struct {
	pinned *deploymentv1.BuildSource
	live   []liveDeployment
	// moved runs them with the stored region settings, which the same update saved.
	moved bool
}

// updateRun saves what a service or job runs in one environment, checked the same way whether or
// not it runs there. Each deployment that runs it there rolls out again with the saved settings;
// where nothing runs, they are only stored.
func (s *ResourceServer) updateRun(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	req *resourcev1.UpdateResourceRequest,
	rollout runRollout,
) (map[string]audit.Change, error) {
	if err := rejectStorage(res, errBucketDeploy, errVolumeDeploy); err != nil {
		return nil, err
	}
	if res.Partial != nil {
		return nil, errPartialRegionEdit
	}
	environmentID := uuid.MustParse(req.GetEnvironmentId())
	config, err := resourceEnvironment(ctx, qtx, res.ID, environmentID)
	if err != nil {
		return nil, err
	}
	if config.RunRevision != req.GetRunRevision() {
		return nil, errRunRevisionMoved
	}
	spec, err := converter.DeserializeResourceSpec(config.Spec, res.Type)
	if err != nil {
		return nil, fmt.Errorf("decode resource environment spec: %w", err)
	}
	before, err := decodeRun(config.Run)
	if err != nil {
		return nil, err
	}
	run := proto.CloneOf(req.GetRun())
	run.Build = before.GetBuild()
	if req.GetRun().GetBuild() != nil {
		run.Build = storedBuild(rollout.pinned)
	}
	rollout.moved = req.GetRegions() != nil || req.GetJob() != nil
	if proto.Equal(run, before) && !rollout.moved {
		return map[string]audit.Change{}, nil
	}
	if err = s.checkRun(ctx, qtx, res, environmentID, spec, run); err != nil {
		return nil, err
	}
	if err = authorizeAttach(ctx, s.authz, before.GetVolume(), run.GetVolume()); err != nil {
		return nil, err
	}
	detached, err := attachedVolume(ctx, qtx, res.ID, environmentID)
	if err != nil {
		return nil, err
	}
	if rollout.moved {
		rollout.live = movedDeployment(rollout.live, spec)
	}
	if err = s.rollOutRun(ctx, qtx, res, environmentID, run, rollout); err != nil {
		return nil, err
	}
	// Each rollout stores what it runs. The save's settings, with their build, are written after them.
	if err = recordRunSettings(ctx, qtx, res.ID, environmentID, run); err != nil {
		return nil, err
	}
	attached, err := attachedVolume(ctx, qtx, res.ID, environmentID)
	if err != nil {
		return nil, err
	}
	changes := runChanges(before, run)
	addVolumeChanges(changes, before.GetVolume(), run.GetVolume(), detached, attached)
	return changes, nil
}

// checkRun refuses run settings a deploy would refuse: variable names, references that do not
// resolve in the environment, secrets the caller may not read or that exceed the size limit.
func (s *ResourceServer) checkRun(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	environmentID uuid.UUID,
	spec *resourcev1.ResourceSpec,
	run *resourcev1.RunSettings,
) error {
	target := varref.Target{}
	if res.Type == genDb.ResourceTypeService {
		render, err := newPlacementRenderer(ctx, qtx, res, environmentID, s.defaults)
		if err != nil {
			return err
		}
		target = varref.Target{Port: spec.GetService().GetRouting().GetPort(), PublicHost: render.hostname}
	}
	_, err := s.deployments.resolveVariables(ctx, qtx, res, environmentID, target, run.GetEnv(), nil)
	return err
}

// movedDeployment is the newest healthy deployment among live, or the newest without a healthy one,
// in each region the stored settings enable; none when nothing is live.
func movedDeployment(live []liveDeployment, stored *resourcev1.ResourceSpec) []liveDeployment {
	if len(live) == 0 {
		return nil
	}
	sortHealthyFirst(live)
	regions := stored.GetService().GetRegions()
	if job := stored.GetJob(); job != nil {
		regions = job.GetRegions()
	}
	var moved []liveDeployment
	for _, region := range regiontarget.Enabled(regions) {
		moved = append(moved, liveDeployment{Deployment: live[0].Deployment, Region: region})
	}
	return moved
}

// rollOutRun deploys each deployment of the rollout again, in its regions, with the saved run
// settings and the pinned image, or without one the image it runs.
func (s *ResourceServer) rollOutRun(
	ctx context.Context,
	qtx *genDb.Queries,
	res genDb.Resource,
	environmentID uuid.UUID,
	run *resourcev1.RunSettings,
	rollout runRollout,
) error {
	if len(rollout.live) == 0 {
		return nil
	}
	env, err := qtx.GetEnvironmentByID(ctx, environmentID)
	if err != nil {
		return fmt.Errorf("get environment: %w", err)
	}
	for _, running := range runningDeployments(rollout.live) {
		snapshot, decodeErr := converter.StoredDeploymentSpec(running.deployment, res.Type)
		if decodeErr != nil {
			return fmt.Errorf("decode deployment %s: %w", running.deployment.ID, decodeErr)
		}
		image := cmp.Or(rollout.pinned, deploymentBuild(snapshot))
		spec := specWithRun(snapshot, run, image, running.regions)
		if job := spec.GetJob(); job != nil {
			// A save changes what the job runs, never when: its schedule, timeout, retries and
			// sizes come from the stored job settings, not from a version a cancel may have left.
			job.Schedule, job.TimeZone, job.TimeoutSeconds, job.Retries, job.Regions = nil, "", nil, nil, nil
		}
		if service := spec.GetService(); service != nil && rollout.moved {
			service.Regions = nil
		}
		input := deploymentInput{spec: spec, platform: workloadplatform.Platform(deploymentPlatform(spec))}
		// The commit describes the image, so it stays only while the image does.
		sha := running.deployment.CommitSha
		if sha != nil && deploymentBuild(snapshot).GetImage() == image.GetImage() {
			input.commit = &deploymentv1.SourceCommit{Sha: *sha, Dirty: running.deployment.CommitDirty}
		}
		d := deploymentRequest{
			req: &deploymentv1.CreateDeploymentRequest{
				ResourceId: res.ID.String(), EnvironmentId: environmentID.String(), Regions: running.regions,
				Spec: spec,
			},
			resource: res,
			env:      env,
			trigger:  genDb.DeploymentTriggerDeploy,
			input:    input,
			setsRun:  true,
		}
		if _, err = s.deployments.deploy(ctx, qtx, d); err != nil {
			return err
		}
	}
	return nil
}

// deploymentPlatform is the platform a service or job snapshot runs on.
func deploymentPlatform(spec *deploymentv1.DeploymentSpec) string {
	if job := spec.GetJob(); job != nil {
		return job.GetPlatform()
	}
	return spec.GetService().GetPlatform()
}

// runChanges pairs each run setting a save changes with its value before, as resource.updated
// records it: the image, the command, the args and each variable by name.
func runChanges(before, after *resourcev1.RunSettings) map[string]audit.Change {
	changes := audit.Diff(
		map[string]any{
			"image":   before.GetBuild().GetImage(),
			"command": strings.Join(before.GetCommand(), " "),
			"args":    strings.Join(before.GetArgs(), " "),
		},
		map[string]any{
			"image":   after.GetBuild().GetImage(),
			"command": strings.Join(after.GetCommand(), " "),
			"args":    strings.Join(after.GetArgs(), " "),
		},
	)
	names := slices.Concat(slices.Collect(maps.Keys(before.GetEnv())), slices.Collect(maps.Keys(after.GetEnv())))
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		was, had := before.GetEnv()[name]
		is, has := after.GetEnv()[name]
		if had != has || was != is {
			changes["env."+name] = audit.Change{Before: was, After: is}
		}
	}
	return changes
}

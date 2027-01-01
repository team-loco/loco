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
	"github.com/team-loco/loco/api/pkg/configplan"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
)

// mountState is the volume of stored or deployed run settings as the file names it. volumes holds the
// slug of each volume by its ID; a volume it lacks keeps its ID for a name.
func mountState(mount *deploymentv1.VolumeMount, volumes map[string]string) *locofile.VolumeMount {
	if mount == nil {
		return nil
	}
	name := cmp.Or(volumes[mount.GetVolumeId()], mount.GetVolumeId())
	return &locofile.VolumeMount{Name: name, Path: mount.GetPath(), User: mount.User}
}

// mount is the volume the file gives a service or job. The operations create a new one first.
func (a *applier) mount(state configplan.State) *deploymentv1.VolumeMount {
	if state.Mount == nil {
		return nil
	}
	return &deploymentv1.VolumeMount{
		VolumeId: a.live.resources[state.Mount.Name].ID.String(), Path: state.Mount.Path, User: state.Mount.User,
	}
}

// addVolume stores the volume's settings in the environment and places it there, empty.
func (a *applier) addVolume(
	ctx context.Context, qtx *genDb.Queries, res genDb.Resource, volume *configplan.Volume,
) error {
	spec := &deploymentv1.VolumeSpec{Region: volume.Region, SizeGib: volume.SizeGiB}
	if err := a.storeStorage(ctx, qtx, res, spec); err != nil {
		return err
	}
	deploymentID, err := a.placer.createVolume(ctx, qtx, res, a.env.ID, spec)
	if err != nil {
		return err
	}
	a.live.resources[res.Slug] = res
	a.recordStorageStarted(res, volume.Region, deploymentID)
	return bumpEnvironmentRevision(ctx, qtx, a.env.ID)
}

func (a *applier) resizeVolume(
	ctx context.Context, qtx *genDb.Queries, res genDb.Resource, volume *configplan.Volume,
) error {
	locked, err := lockVolume(ctx, qtx, res.ID, a.env.ID, a.silentAfter)
	if err != nil {
		return err
	}
	deploymentID, err := a.placer.resizeVolume(ctx, qtx, res, a.env.ID, locked, volume.SizeGiB)
	if err != nil {
		return err
	}
	a.recordStorageStarted(res, volume.Region, deploymentID)
	return bumpEnvironmentRevision(ctx, qtx, a.env.ID)
}

// deleteVolume deletes a volume of a preview at once, and any other after volumeRetention. While an older
// version still runs with the volume or another volume waits for one of its backups, a preview's is due at
// once and the sweeper deletes it after that.
func (a *applier) deleteVolume(ctx context.Context, qtx *genDb.Queries, res genDb.Resource) error {
	if _, err := lockVolume(ctx, qtx, res.ID, a.env.ID, a.silentAfter); err != nil {
		return err
	}
	target := volumeTarget{resource: res, env: a.env}
	err := checkVolumeRemovable(ctx, qtx, target)
	held := removableLater(err)
	if err != nil && !held {
		return err
	}
	retention := volumeRetention
	if isPreview(a.env) {
		if !held {
			return removeVolume(ctx, a.tx, qtx, a.purges, target, audit.Record)
		}
		retention = 0
	}
	_, err = scheduleVolumeDelete(ctx, a.tx, target, retention, a.silentAfter)
	return err
}

// leaveVolumes detaches every volume that an operation takes its service or job off, before any operation
// gives the volume to another one or deletes it. The service or job stores its new settings when it deploys,
// or after the operations when it waits for a build.
func (a *applier) leaveVolumes(ctx context.Context, qtx *genDb.Queries, operations []configplan.Operation) error {
	for _, op := range operations {
		if !op.LeavesVolume {
			continue
		}
		if err := qtx.DetachVolume(ctx, genDb.DetachVolumeParams{
			ResourceID: a.live.resources[op.Service].ID, EnvironmentID: a.env.ID,
		}); err != nil {
			return fmt.Errorf("detach volume: %w", err)
		}
	}
	return nil
}

// applyOrder orders the operations: buckets, and new or larger volumes, before the services and jobs that
// use them; deletes of services and jobs, which free their volumes, before the other services and jobs;
// volume deletes last.
func applyOrder(operations []configplan.Operation) []configplan.Operation {
	const (
		storage = iota
		deletes
		rest
		volumeDeletes
	)
	step := func(op configplan.Operation) int {
		deleted := op.Kind == configplan.KindDelete
		switch {
		case op.Type == resourcev1.ResourceType_RESOURCE_TYPE_VOLUME && deleted:
			return volumeDeletes
		case op.Type == resourcev1.ResourceType_RESOURCE_TYPE_VOLUME,
			op.Type == resourcev1.ResourceType_RESOURCE_TYPE_BUCKET:
			return storage
		case deleted:
			return deletes
		default:
			return rest
		}
	}
	return slices.SortedStableFunc(slices.Values(operations), func(a, b configplan.Operation) int {
		return step(a) - step(b)
	})
}

// imageMountErrors reports each image that keeps files inside the folder its service or job sees the volume at.
func imageMountErrors(
	ctx context.Context, q genDb.Querier, operations []configplan.Operation,
) ([]configplan.Error, error) {
	var errs []configplan.Error
	for _, op := range operations {
		if op.Desired.Mount == nil || op.Desired.Image == "" {
			continue
		}
		mount := &deploymentv1.VolumeMount{Path: op.Desired.Mount.Path}
		refusal, err := imageVolumesRefusal(ctx, q, stateImage(op.Desired), mount)
		if err != nil {
			return nil, err
		}
		if refusal != "" {
			errs = append(errs, configplan.Error{
				Service: op.Service, Path: volumePathField, Err: fmt.Errorf("%s", refusal),
			})
		}
	}
	return errs, nil
}

// warnOfFolders adds the folder warnings of each operation that changes the image or the mount.
func warnOfFolders(
	ctx context.Context, q genDb.Querier, operations []configplan.Operation, live liveEnvironment,
) error {
	for i, op := range operations {
		changed := func(change configplan.Change) bool { return configplan.ChangesImageOrMount(change.Path) }
		if op.Desired.Mount == nil || !slices.ContainsFunc(op.Changes, changed) {
			continue
		}
		folders := op.Desired.ImageVolumes
		if op.Desired.Image == "" {
			var err error
			if folders, err = builtFolders(ctx, q, live.configurations[live.resources[op.Service].ID]); err != nil {
				return err
			}
		}
		operations[i].Warnings = slices.Concat(op.Warnings, folderWarnings(op.Desired.Mount.Path, folders))
	}
	return nil
}

// builtFolders are the folders the stored build of a service or job declares with VOLUME, nil without a build.
func builtFolders(ctx context.Context, q genDb.Querier, config genDb.ResourceEnvironment) ([]string, error) {
	if config.Run == nil {
		return nil, nil
	}
	run, err := decodeRun(config.Run)
	if err != nil || run.GetBuild().GetBuildId() == "" {
		return nil, err
	}
	volumes, _, err := imageFolders(ctx, q, run.GetBuild())
	return volumes.GetPaths(), err
}

// volumeUseErrors reports each operation that gives a service or job a volume, or deletes one, while another
// service or job keeps it: what syncVolumeMount and deleteVolume refuse once the operations have freed theirs.
func volumeUseErrors(
	ctx context.Context,
	q genDb.Querier,
	operations []configplan.Operation,
	live liveEnvironment,
	environmentID uuid.UUID,
) ([]configplan.Error, error) {
	byResource := make(map[uuid.UUID]configplan.Operation, len(operations))
	wanted := map[uuid.UUID]configplan.Operation{}
	for _, op := range operations {
		byResource[live.resources[op.Service].ID] = op
		if op.Type == resourcev1.ResourceType_RESOURCE_TYPE_VOLUME && op.Kind == configplan.KindDelete {
			wanted[live.resources[op.Service].ID] = op
		}
		if op.Desired.Mount != nil {
			wanted[live.resources[op.Desired.Mount.Name].ID] = op
		}
	}
	// A volume the operations create has no resource yet.
	delete(wanted, uuid.Nil)
	if len(wanted) == 0 {
		return nil, nil
	}
	users, err := q.ListVolumeUsers(ctx, slices.Collect(maps.Keys(wanted)))
	if err != nil {
		return nil, fmt.Errorf("list volume users: %w", err)
	}
	users = slices.DeleteFunc(users, func(user genDb.ListVolumeUsersRow) bool {
		op := byResource[user.ID]
		return user.EnvironmentID != environmentID || frees(op, user)
	})
	var errs []configplan.Error
	for volumeID, op := range wanted {
		if op.Kind == configplan.KindDelete {
			if err = deleteRefusal(volumeHolder(users, volumeID, uuid.Nil), op.Service); err != nil &&
				!errors.Is(err, errVolumeHeld) {
				errs = append(errs, configplan.Error{Service: op.Service, Err: err})
			}
			continue
		}
		taker := live.resources[op.Service].ID
		if attachedTo(users, volumeID, taker) {
			continue
		}
		if err = attachRefusal(volumeHolder(users, volumeID, taker)); err != nil {
			errs = append(errs, configplan.Error{Service: op.Service, Path: configplan.PathVolume, Err: err})
		}
	}
	slices.SortFunc(errs, func(a, b configplan.Error) int { return strings.Compare(a.Service, b.Service) })
	return errs, nil
}

// frees reports whether the operation on the user ends this use of the volume: a delete ends every use, and an
// update that leaves the volume ends the attachment but not an older version that still runs.
func frees(op configplan.Operation, user genDb.ListVolumeUsersRow) bool {
	if op.Kind == configplan.KindDelete {
		return true
	}
	return op.LeavesVolume && user.Attached
}

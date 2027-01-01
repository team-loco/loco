package service

import (
	"cmp"
	"context"
	"fmt"
	"slices"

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

func (a *applier) growVolume(
	ctx context.Context, qtx *genDb.Queries, res genDb.Resource, volume *configplan.Volume,
) error {
	locked, err := lockVolume(ctx, qtx, res.ID, a.env.ID, a.silentAfter)
	if err != nil {
		return err
	}
	deploymentID, err := a.placer.growVolume(ctx, qtx, res, a.env.ID, locked, volume.SizeGiB)
	if err != nil {
		return err
	}
	a.recordStorageStarted(res, volume.Region, deploymentID)
	return bumpEnvironmentRevision(ctx, qtx, a.env.ID)
}

// deleteVolume deletes a volume of a preview at once, and any other after volumeRetention. An older
// version of the service or job that used it can still run.
func (a *applier) deleteVolume(ctx context.Context, qtx *genDb.Queries, res genDb.Resource) error {
	if _, err := lockVolume(ctx, qtx, res.ID, a.env.ID, a.silentAfter); err != nil {
		return err
	}
	target := volumeTarget{resource: res, env: a.env}
	user, err := volumeUser(ctx, qtx, target)
	if err != nil {
		return err
	}
	if user != nil && !user.GetDetached() {
		return errVolumeInUse.Detail("%s uses %s", user.GetResourceSlug(), res.Slug)
	}
	if isPreview(a.env) {
		return removeVolume(ctx, a.tx, qtx, a.purges, target, audit.Record)
	}
	_, err = scheduleVolumeDelete(ctx, a.tx, target, a.silentAfter)
	return err
}

// applyOrder orders the operations: buckets, and new or larger volumes, before the services and jobs that
// use them; the services and jobs that leave a volume before those that take one; volume deletes last.
func applyOrder(operations []configplan.Operation, live liveEnvironment) []configplan.Operation {
	const (
		storage = iota
		leavesVolume
		rest
		volumeDelete
	)
	mounts := make(map[string]*locofile.VolumeMount, len(live.services))
	for _, service := range live.services {
		mounts[service.Name] = service.State.Mount
	}
	step := func(op configplan.Operation) int {
		mount := mounts[op.Service]
		switch {
		case op.Type == resourcev1.ResourceType_RESOURCE_TYPE_BUCKET:
			return storage
		case op.Type == resourcev1.ResourceType_RESOURCE_TYPE_VOLUME && op.Kind == configplan.KindDelete:
			return volumeDelete
		case op.Type == resourcev1.ResourceType_RESOURCE_TYPE_VOLUME:
			return storage
		case mount != nil && freesVolume(op, mount.Name):
			return leavesVolume
		default:
			return rest
		}
	}
	return slices.SortedStableFunc(slices.Values(operations), func(a, b configplan.Operation) int {
		return step(a) - step(b)
	})
}

// freesVolume reports whether the operation on the service or job that uses the volume leaves it free.
func freesVolume(op configplan.Operation, volume string) bool {
	if op.Kind == configplan.KindDelete {
		return true
	}
	return !stopsService(op) && (op.Desired.Mount == nil || op.Desired.Mount.Name != volume)
}

// mountErrors reports what stops the operations' volumes: an image that keeps files inside the folder of a
// mount, a volume that another service or job has or still runs with, and the delete of one in use.
func mountErrors(
	ctx context.Context,
	q genDb.Querier,
	operations []configplan.Operation,
	live liveEnvironment,
	environmentID uuid.UUID,
) ([]configplan.Error, error) {
	byService := make(map[string]configplan.Operation, len(operations))
	// taker is the operation that deletes each volume or attaches it to a service or job.
	taker := map[uuid.UUID]configplan.Operation{}
	attached := map[string]string{}
	for _, service := range live.services {
		if service.State.Mount != nil {
			attached[service.Name] = service.State.Mount.Name
		}
	}
	var errs []configplan.Error
	for _, op := range operations {
		byService[op.Service] = op
		if op.Type == resourcev1.ResourceType_RESOURCE_TYPE_VOLUME && op.Kind == configplan.KindDelete {
			taker[live.resources[op.Service].ID] = op
		}
		mount := op.Desired.Mount
		if mount == nil {
			continue
		}
		if volume, exists := live.resources[mount.Name]; exists && attached[op.Service] != mount.Name {
			taker[volume.ID] = op
		}
		if op.Desired.Image == "" {
			continue
		}
		refusal, err := imageVolumesRefusal(
			ctx, q, stateImage(op.Desired), &deploymentv1.VolumeMount{Path: mount.Path},
		)
		if err != nil {
			return nil, err
		}
		if refusal != "" {
			errs = append(errs, configplan.Error{
				Service: op.Service, Path: volumePathField, Err: fmt.Errorf("%s", refusal),
			})
		}
	}
	volumeIDs := make([]uuid.UUID, 0, len(taker))
	for id := range taker {
		volumeIDs = append(volumeIDs, id)
	}
	if len(volumeIDs) == 0 {
		return errs, nil
	}
	users, err := q.ListVolumeUsers(ctx, volumeIDs)
	if err != nil {
		return nil, fmt.Errorf("list volume users: %w", err)
	}
	for _, user := range users {
		op := taker[user.VolumeID]
		if user.EnvironmentID != environmentID || user.Slug == op.Service {
			continue
		}
		userOp, planned := byService[user.Slug]
		deletes, deleted := op.Kind == configplan.KindDelete, planned && userOp.Kind == configplan.KindDelete
		switch {
		case user.Attached && planned && freesVolume(userOp, attached[user.Slug]):
		case user.Attached && deletes:
			errs = append(errs, configplan.Error{
				Service: op.Service, Err: errVolumeInUse.Detail("%s uses %s", user.Slug, op.Service),
			})
		case user.Attached:
			errs = append(errs, configplan.Error{
				Service: op.Service, Path: configplan.PathVolume, Err: errVolumeTaken.Detail("%s has it", user.Slug),
			})
		case !deletes && !deleted:
			errs = append(errs, configplan.Error{
				Service: op.Service,
				Path:    configplan.PathVolume,
				Err:     errVolumeHeld.Detail("%s runs with it", user.Slug),
			})
		}
	}
	return errs, nil
}

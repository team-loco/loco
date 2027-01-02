package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/advisorylock"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/purge"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

const (
	// volumeRetention is how long Loco keeps the disk of a deleted volume.
	volumeRetention = 48 * time.Hour
	// volumeSweepBatch is the number of due volumes a sweep lists at a time.
	volumeSweepBatch = 100
)

var (
	errNotVolume     = rpcerr.NewCoded(connect.CodeFailedPrecondition, "the resource is not a volume")
	errVolumeMissing = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the volume does not exist in this environment",
	)
	errVolumeInUse = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"a service or job uses the volume; detach it first",
	)
	errVolumeHeld = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"an older version of a service or job still uses the volume; to free it, deploy a version that starts, "+
			"cancel the job's run, or delete the service or job",
	)
	errVolumeDeleting = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the volume is being deleted; restore it first",
	)
	errVolumeNotDeleting = rpcerr.NewCoded(connect.CodeFailedPrecondition, "the volume is not being deleted")
	errVolumeConfirm     = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"the confirmation does not match the volume's name",
	)
	errVolumeDeploy = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"a volume has no deploys: Loco places it when it is created or grown",
	)
	errVolumeDomain = rpcerr.NewCoded(connect.CodeInvalidArgument, "a volume receives no traffic and takes no domain")
	errAddVolume    = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"a volume belongs to the environment it was created in; create a volume in the other environment",
	)
	errVolumeWithRules = rpcerr.NewCoded(
		connect.CodeInvalidArgument, "save a volume's size and a bucket's rules in separate requests",
	)
	errVolumeDelete = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"a volume is deleted in one environment at a time; use DeleteVolume or loco volume delete",
	)
	errVolumesHeld = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"it still holds volumes, including deleted ones that can be restored; delete each of them for good first",
	)
)

// createVolume places a new volume in its region, inside the transaction that stored its settings.
func (p *StoragePlacer) createVolume(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	environmentID uuid.UUID,
	spec *deploymentv1.VolumeSpec,
) (uuid.UUID, error) {
	clusters, err := eligibleClusters(ctx, qtx, p.clusterSilentAfter, p.defaults.TargetPlatform)
	if err != nil {
		return uuid.Nil, err
	}
	cluster, found := clusterForRegion(clusters, spec.GetRegion())
	if !found {
		return uuid.Nil, errNoActiveCluster.Detail("%s", spec.GetRegion())
	}
	if spec.GetRestoreFrom() != nil {
		if err = p.checkVolumeRestore(ctx, qtx, environmentID, cluster, spec); err != nil {
			return uuid.Nil, err
		}
	}
	largest, err := lockVolumeRoom(ctx, qtx, cluster.ID, cluster.VolumeLargestFreeBytes)
	if err != nil {
		return uuid.Nil, err
	}
	if err = configplan.CheckVolumeRoom(cluster.Region, cluster.Volumes, largest, spec.GetSizeGib()); err != nil {
		return uuid.Nil, err
	}
	if err = p.checkVolumeLimits(ctx, qtx, resource.WorkspaceID, spec.GetSizeGib(), spec.GetSizeGib()); err != nil {
		return uuid.Nil, err
	}
	target := placementTarget{region: cluster.Region, clusterID: cluster.ID}
	return p.placeStorage(ctx, qtx, resource, environmentID, target, false)
}

// resizeVolume stores a new size for the volume the caller locked and places it again on the cluster that
// holds it. The same size changes nothing and returns no deployment.
func (p *StoragePlacer) resizeVolume(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	environmentID uuid.UUID,
	volume lockedVolume,
	sizeGiB int32,
) (uuid.UUID, error) {
	if volume.VolumeDeleteAfter != nil {
		return uuid.Nil, errVolumeDeleting.Detail("%s", volume.Slug)
	}
	added := sizeGiB - volume.spec.GetSizeGib()
	if added == 0 {
		return uuid.Nil, nil
	}
	if minimum := configplan.MinVolumeSize(volume.VolumeSizeGib, volume.spec.GetSizeGib()); sizeGiB < minimum {
		return uuid.Nil, configplan.ErrVolumeShrinks.Detail("%s needs at least %d GiB", volume.Slug, minimum)
	}
	if added > 0 {
		largest := volume.VolumeLargestFreeBytes
		// A volume with no cluster has no storage.
		if volume.ClusterID != nil {
			var err error
			if largest, err = lockVolumeRoom(ctx, qtx, *volume.ClusterID, largest); err != nil {
				return uuid.Nil, err
			}
		}
		if err := configplan.CheckVolumeRoom(volume.Region, volume.ClusterVolumes, largest, added); err != nil {
			return uuid.Nil, err
		}
	}
	target := volumeTarget{resource: resource, env: genDb.Environment{ID: environmentID}}
	if err := storeVolumeSize(ctx, qtx, target, volume, sizeGiB); err != nil {
		return uuid.Nil, err
	}
	if added > 0 {
		if err := p.checkVolumeLimits(ctx, qtx, resource.WorkspaceID, sizeGiB, added); err != nil {
			return uuid.Nil, err
		}
	}
	return p.replaceStorage(ctx, qtx, resource, environmentID)
}

// checkVolumeLimits refuses a volume of sizeGiB past the organization's largest volume, and the
// addedGiB of it the transaction stored when they take the organization past its volume storage
// limit. Its lock makes concurrent creates and resizes count each other.
func (p *StoragePlacer) checkVolumeLimits(
	ctx context.Context, qtx *genDb.Queries, workspaceID uuid.UUID, sizeGiB, addedGiB int32,
) error {
	organizationID, counts, err := workspaceLimits(ctx, qtx, p.counts, workspaceID)
	if err != nil {
		return err
	}
	largest, err := limits.MaxVolumeSizeGiB.Get(counts)
	if err != nil {
		return err
	}
	if sizeGiB > largest {
		return limits.ErrLimitReached.Detail(
			"a volume can have at most %d GiB, and this one would have %d GiB; "+
				"choose a smaller size or ask a Loco administrator to raise %s",
			largest, sizeGiB, limits.MaxVolumeSizeGiB.Env,
		)
	}
	if err = qtx.LockOrg(ctx, genDb.LockOrgParams{
		Class: advisorylock.OrgVolumes, OrgID: organizationID,
	}); err != nil {
		return fmt.Errorf("lock volume storage: %w", err)
	}
	total, err := qtx.SumOrgVolumeSize(ctx, organizationID)
	if err != nil {
		return fmt.Errorf("sum volume sizes: %w", err)
	}
	return limits.VolumeStorageGiB.Check(counts, total-int64(addedGiB), int64(addedGiB))
}

// lockedVolume is a volume in one environment, whose settings the transaction holds.
type lockedVolume struct {
	genDb.LockVolumeRow

	spec *deploymentv1.VolumeSpec
}

func lockVolume(
	ctx context.Context, qtx *genDb.Queries, volumeID, environmentID uuid.UUID, silentAfter time.Duration,
) (lockedVolume, error) {
	row, err := qtx.LockVolume(ctx, genDb.LockVolumeParams{
		VolumeID: volumeID, EnvironmentID: environmentID, SilentAfterSeconds: silentAfter.Seconds(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return lockedVolume{}, errVolumeMissing
	}
	if err != nil {
		return lockedVolume{}, fmt.Errorf("lock volume: %w", err)
	}
	spec, err := converter.DeserializeResourceSpec(row.Spec, genDb.ResourceTypeVolume)
	if err != nil {
		return lockedVolume{}, fmt.Errorf("decode volume configuration: %w", err)
	}
	return lockedVolume{LockVolumeRow: row, spec: spec.GetVolume()}, nil
}

// updateVolume resizes a volume in one environment, checked against the revision the caller loaded.
func (s *ResourceServer) updateVolume(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	environmentID uuid.UUID,
	req *resourcev1.UpdateResourceRequest,
) (map[string]audit.Change, error) {
	if resource.Type != genDb.ResourceTypeVolume {
		return nil, errNotVolume
	}
	// A cluster's report of the disk's size holds the resource.
	if err := lockResource(ctx, qtx, resource.ID); err != nil {
		return nil, err
	}
	volume, err := lockVolume(ctx, qtx, resource.ID, environmentID, s.clusterSilentAfter)
	if err != nil {
		return nil, err
	}
	if volume.Revision != req.GetRevision() {
		return nil, errResourceRevisionMoved
	}
	if _, err = s.placer.resizeVolume(ctx, qtx, resource, environmentID, volume, req.GetVolumeSizeGib()); err != nil {
		return nil, err
	}
	return audit.Diff(
		map[string]any{fieldVolumeSize: volume.spec.GetSizeGib()},
		map[string]any{fieldVolumeSize: req.GetVolumeSizeGib()},
	), nil
}

// fieldVolumeSize names a volume's size in resource.updated.
const fieldVolumeSize = "sizeGib"

// DeleteVolume marks a volume for deletion after volumeRetention, or deletes it at once in a preview
// environment or when a second request skips the rest of that time.
func (s *ResourceServer) DeleteVolume(
	ctx context.Context,
	req *resourcev1.DeleteVolumeRequest,
) (*resourcev1.DeleteVolumeResponse, error) {
	target, err := s.volumeTarget(ctx, req.GetResourceId(), req.GetEnvironmentId(), actions.DeleteResource)
	if err != nil {
		return nil, err
	}
	var deleteAfter *time.Time
	err = s.changeVolume(ctx, target, func(tx pgx.Tx, qtx *genDb.Queries, volume lockedVolume) error {
		if req.GetConfirmSlug() != volume.Slug {
			return errVolumeConfirm.Detail("expected %s", volume.Slug)
		}
		deleting := volume.VolumeDeleteAfter != nil
		switch {
		case isPreview(target.env) || deleting && req.GetSkipRetention():
			return removeUnusedVolume(ctx, tx, qtx, s.purges, target)
		case deleting:
			deleteAfter = volume.VolumeDeleteAfter
			return nil
		case req.GetSkipRetention():
			return errVolumeNotDeleting.Detail("%s", volume.Slug)
		}
		deleteErr := checkVolumeUnused(ctx, qtx, target)
		if deleteErr != nil {
			return deleteErr
		}
		deleteAfter, deleteErr = scheduleVolumeDelete(ctx, tx, target, volumeRetention, s.clusterSilentAfter)
		return deleteErr
	})
	if err != nil {
		return nil, err
	}
	return &resourcev1.DeleteVolumeResponse{DeleteAfter: optionalTimestamp(deleteAfter)}, nil
}

// RestoreVolume keeps a volume that is being deleted.
func (s *ResourceServer) RestoreVolume(
	ctx context.Context,
	req *resourcev1.RestoreVolumeRequest,
) (*resourcev1.RestoreVolumeResponse, error) {
	target, err := s.volumeTarget(ctx, req.GetResourceId(), req.GetEnvironmentId(), actions.UpdateResource)
	if err != nil {
		return nil, err
	}
	err = s.changeVolume(ctx, target, func(tx pgx.Tx, qtx *genDb.Queries, volume lockedVolume) error {
		if volume.VolumeDeleteAfter == nil {
			return errVolumeNotDeleting.Detail("%s", volume.Slug)
		}
		if restoreErr := qtx.SetVolumeDeleteAfter(ctx, genDb.SetVolumeDeleteAfterParams{
			VolumeID: target.resource.ID, EnvironmentID: target.env.ID,
		}); restoreErr != nil {
			return fmt.Errorf("restore volume: %w", restoreErr)
		}
		// A problem reported during the deletion was not recorded.
		if forgetErr := qtx.ForgetSavedStatus(ctx, genDb.ForgetSavedStatusParams{
			ResourceID: target.resource.ID, EnvironmentID: target.env.ID,
		}); forgetErr != nil {
			return fmt.Errorf("forget saved volume status: %w", forgetErr)
		}
		if statusErr := recordRegionStatuses(ctx, tx, target.resource.ID, s.clusterSilentAfter); statusErr != nil {
			return statusErr
		}
		if auditErr := audit.Record(ctx, qtx, target.action(audit.VolumeRestored, nil)); auditErr != nil {
			return auditErr
		}
		return bumpEnvironmentRevision(ctx, qtx, target.env.ID)
	})
	if err != nil {
		return nil, err
	}
	return &resourcev1.RestoreVolumeResponse{}, nil
}

// volumeTarget is one volume in one environment.
type volumeTarget struct {
	resource genDb.Resource
	env      genDb.Environment
}

func (t volumeTarget) action(name string, data map[string]any) audit.Action {
	return audit.Action{
		Name:          name,
		EnvironmentID: new(t.env.ID),
		WorkspaceID:   new(t.resource.WorkspaceID),
		ResourceID:    new(t.resource.ID),
		Target:        audit.Target{Type: events.SubjectResource, ID: new(t.resource.ID), Name: t.resource.Name},
		Data:          data,
	}
}

// volumeTarget authorizes action on the volume and reads it and its environment.
func (s *ResourceServer) volumeTarget(
	ctx context.Context,
	rawResourceID, rawEnvironmentID string,
	action actions.Action,
) (volumeTarget, error) {
	resourceID, err := parseID("resource_id", rawResourceID)
	if err != nil {
		return volumeTarget{}, err
	}
	if err = authorize(ctx, s.authz, action, resourceID); err != nil {
		return volumeTarget{}, err
	}
	resource, err := s.queries.GetResourceByID(ctx, resourceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return volumeTarget{}, ErrResourceNotFound
	}
	if err != nil {
		return volumeTarget{}, fmt.Errorf("get resource: %w", err)
	}
	if resource.Type != genDb.ResourceTypeVolume {
		return volumeTarget{}, errNotVolume
	}
	env, err := resourceConfigurationEnvironment(ctx, s.queries, resource.WorkspaceID, rawEnvironmentID)
	if err != nil {
		return volumeTarget{}, err
	}
	return volumeTarget{resource: resource, env: env}, nil
}

// changeVolume runs change in a transaction that holds the workspace's environments and the volume.
func (s *ResourceServer) changeVolume(
	ctx context.Context,
	target volumeTarget,
	change func(tx pgx.Tx, qtx *genDb.Queries, volume lockedVolume) error,
) error {
	return inTx(ctx, s.db, func(tx pgx.Tx) error {
		qtx := genDb.New(tx)
		volume, err := lockVolumeForChange(ctx, qtx, target, s.clusterSilentAfter)
		if err != nil {
			return err
		}
		return change(tx, qtx, volume)
	})
}

func lockVolumeForChange(
	ctx context.Context, qtx *genDb.Queries, target volumeTarget, silentAfter time.Duration,
) (lockedVolume, error) {
	if err := lockWorkspaceEnvironments(ctx, qtx, target.resource.WorkspaceID); err != nil {
		return lockedVolume{}, err
	}
	if err := lockResource(ctx, qtx, target.resource.ID); err != nil {
		return lockedVolume{}, err
	}
	return lockVolume(ctx, qtx, target.resource.ID, target.env.ID, silentAfter)
}

// scheduleVolumeDelete marks a volume for deletion after retention and returns
// when that is. The caller holds the volume's lock.
func scheduleVolumeDelete(
	ctx context.Context, tx pgx.Tx, target volumeTarget, retention, silentAfter time.Duration,
) (*time.Time, error) {
	qtx := genDb.New(tx)
	deleteAfter := time.Now().Add(retention)
	if err := qtx.SetVolumeDeleteAfter(ctx, genDb.SetVolumeDeleteAfterParams{
		DeleteAfter: &deleteAfter, VolumeID: target.resource.ID, EnvironmentID: target.env.ID,
	}); err != nil {
		return nil, fmt.Errorf("mark volume for deletion: %w", err)
	}
	if err := recordRegionStatuses(ctx, tx, target.resource.ID, silentAfter); err != nil {
		return nil, err
	}
	if err := audit.Record(ctx, qtx, target.action(
		audit.VolumeDeleteScheduled, map[string]any{events.FieldDeleteAfter: deleteAfter.UTC().Format(time.RFC3339)},
	)); err != nil {
		return nil, err
	}
	return &deleteAfter, bumpEnvironmentRevision(ctx, qtx, target.env.ID)
}

// removeUnusedVolume deletes a volume at once. The caller holds the volume's lock.
func removeUnusedVolume(
	ctx context.Context, tx pgx.Tx, qtx *genDb.Queries, purges *purge.Queue, target volumeTarget,
) error {
	if err := checkVolumeRemovable(ctx, qtx, target); err != nil {
		return err
	}
	return removeVolume(ctx, tx, qtx, purges, target, audit.Record)
}

// checkVolumeRemovable refuses a volume that something uses, or that another one is being restored from.
func checkVolumeRemovable(ctx context.Context, qtx *genDb.Queries, target volumeTarget) error {
	if err := checkVolumeUnused(ctx, qtx, target); err != nil {
		return err
	}
	return checkNotRestoredFrom(ctx, qtx, target)
}

// removableLater is whether what checkVolumeRemovable refused ends by itself.
func removableLater(err error) bool {
	return errors.Is(err, errVolumeHeld) || errors.Is(err, errRestoredFrom)
}

// checkVolumeUnused refuses a volume a service or job has with errVolumeInUse, and one an older version still
// runs with, with errVolumeHeld.
func checkVolumeUnused(ctx context.Context, qtx *genDb.Queries, target volumeTarget) error {
	holder, err := findVolumeHolder(ctx, qtx, target.resource.ID, target.env.ID, uuid.Nil)
	if err != nil {
		return err
	}
	return deleteRefusal(holder, target.resource.Slug)
}

// removeVolume deletes a volume's disk and everything the environment holds of it, and the resource
// once no environment has it.
func removeVolume(
	ctx context.Context,
	tx pgx.Tx,
	qtx *genDb.Queries,
	purges *purge.Queue,
	target volumeTarget,
	record func(context.Context, genDb.Querier, audit.Action) error,
) error {
	resourceID, environmentID := target.resource.ID, target.env.ID
	placements, err := qtx.ListResourceEnvironmentPlacements(ctx, genDb.ListResourceEnvironmentPlacementsParams{
		ResourceID: resourceID, EnvironmentID: environmentID,
	})
	if err != nil {
		return fmt.Errorf("list volume placements: %w", err)
	}
	for _, placement := range placements {
		if err = removePlacement(ctx, qtx, resourceID, environmentID, placement.ClusterID); err != nil {
			return err
		}
	}
	if err = qtx.DeleteResourceEnvironmentDeployments(ctx, genDb.DeleteResourceEnvironmentDeploymentsParams{
		ResourceID: resourceID, EnvironmentID: environmentID,
	}); err != nil {
		return fmt.Errorf("delete volume deployments: %w", err)
	}
	if _, err = qtx.DeleteResourceEnvironment(ctx, genDb.DeleteResourceEnvironmentParams{
		ResourceID: resourceID, EnvironmentID: environmentID,
	}); err != nil {
		return fmt.Errorf("delete volume settings: %w", err)
	}
	if err = bumpEnvironmentRevision(ctx, qtx, environmentID); err != nil {
		return err
	}
	if err = record(ctx, qtx, target.action(audit.VolumeDeleted, nil)); err != nil {
		return err
	}
	remaining, err := qtx.ListResourceEnvironments(ctx, []uuid.UUID{resourceID})
	if err != nil {
		return fmt.Errorf("list volume environments: %w", err)
	}
	if len(remaining) > 0 {
		return nil
	}
	if err = qtx.DeleteResource(ctx, resourceID); err != nil {
		return fmt.Errorf("delete resource: %w", err)
	}
	if err = events.Observe(ctx, qtx, events.Observation{
		Type:        events.ResourceDeleted,
		WorkspaceID: new(target.resource.WorkspaceID),
		ResourceID:  new(resourceID),
		SubjectType: events.SubjectResource,
		SubjectID:   new(resourceID),
		Data:        map[string]any{events.FieldName: target.resource.Name},
	}); err != nil {
		return err
	}
	return purges.Enqueue(ctx, tx, purge.Resource(target.resource.WorkspaceID, resourceID))
}

// checkNoVolumes refuses to delete the environments that scope selects while one that is not a
// preview has a volume, in its retention included, and names them.
func checkNoVolumes(ctx context.Context, qtx *genDb.Queries, scope genDb.ListHeldVolumesParams) error {
	volumes, err := qtx.ListHeldVolumes(ctx, scope)
	if err != nil {
		return fmt.Errorf("list volumes: %w", err)
	}
	if len(volumes) == 0 {
		return nil
	}
	names := make([]string, 0, len(volumes))
	for _, volume := range volumes {
		names = append(names, volume.Slug+" in "+volume.EnvironmentSlug)
	}
	return errVolumesHeld.Detail("%s", strings.Join(names, ", "))
}

// VolumeSweeper deletes the volumes whose retention has passed.
type VolumeSweeper struct {
	db     *pgxpool.Pool
	purges *purge.Queue
}

// NewVolumeSweeper returns a sweeper of the volumes in db that queues the purge of their telemetry
// on purges.
func NewVolumeSweeper(db *pgxpool.Pool, purges *purge.Queue) *VolumeSweeper {
	return &VolumeSweeper{db: db, purges: purges}
}

// Run deletes each due volume in a transaction of its own, in deletion order, until none is left or
// ctx's deadline is near. A volume that fails stays for the next run and holds up no other.
func (s *VolumeSweeper) Run(ctx context.Context) error {
	deadline, hasDeadline := ctx.Deadline()
	params := genDb.ListDueVolumesParams{Now: time.Now(), MaxVolumes: volumeSweepBatch}
	var errs []error
	for !hasDeadline || time.Until(deadline) > sweepMargin {
		due, err := genDb.New(s.db).ListDueVolumes(ctx, params)
		if err != nil {
			return errors.Join(append(errs, fmt.Errorf("list due volumes: %w", err))...)
		}
		for _, volume := range due {
			if err = s.remove(ctx, volume, params.Now); err != nil {
				errs = append(errs, fmt.Errorf("delete volume %s: %w", volume.ResourceID, err))
			}
		}
		if len(due) < volumeSweepBatch {
			break
		}
		last := due[len(due)-1]
		params.AfterDeleteAfter = last.DeleteAfter
		params.AfterResourceID, params.AfterEnvironmentID = last.ResourceID, last.EnvironmentID
	}
	return errors.Join(errs...)
}

func (s *VolumeSweeper) remove(ctx context.Context, due genDb.ListDueVolumesRow, now time.Time) error {
	return inTx(ctx, s.db, func(tx pgx.Tx) error {
		qtx := genDb.New(tx)
		resource, err := qtx.GetResourceByID(ctx, due.ResourceID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("get resource: %w", err)
		}
		env, err := qtx.GetEnvironmentByID(ctx, due.EnvironmentID)
		if err != nil {
			return fmt.Errorf("get environment: %w", err)
		}
		target := volumeTarget{resource: resource, env: env}
		volume, err := lockVolumeForChange(ctx, qtx, target, 0)
		if errors.Is(err, errVolumeMissing) || errors.Is(err, ErrResourceNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		// Someone may have restored it since it was listed.
		if volume.VolumeDeleteAfter == nil || volume.VolumeDeleteAfter.After(now) {
			return nil
		}
		// A version that still runs with the volume, or a restore from it, keeps it until a later sweep.
		if err = checkVolumeRemovable(ctx, qtx, target); removableLater(err) {
			return nil
		}
		if err != nil {
			return err
		}
		return removeVolume(ctx, tx, qtx, s.purges, target, audit.RecordSystem)
	})
}

// volumeUsers returns the service or job each volume is attached to, by environment.
func volumeUsers(
	ctx context.Context, q genDb.Querier, volumeIDs []uuid.UUID,
) (map[resourceEnvironmentKey]*resourcev1.VolumeUser, error) {
	rows, err := q.ListVolumeUsers(ctx, volumeIDs)
	if err != nil {
		return nil, fmt.Errorf("list volume users: %w", err)
	}
	users := make(map[resourceEnvironmentKey]*resourcev1.VolumeUser, len(rows))
	for _, row := range rows {
		key := resourceEnvironmentKey{row.VolumeID, row.EnvironmentID}
		// The service or job whose settings name the volume comes first.
		if users[key] != nil {
			continue
		}
		userType, typeErr := resourceTypeProto(string(row.Type))
		if typeErr != nil {
			return nil, typeErr
		}
		users[key] = &resourcev1.VolumeUser{
			ResourceId: row.ID.String(), ResourceSlug: row.Slug, ResourceName: row.Name, ResourceType: userType,
			Detached: !row.Attached,
		}
	}
	return users, nil
}

func volumeResourceIDs(resources []genDb.Resource) []uuid.UUID {
	var ids []uuid.UUID
	for _, resource := range resources {
		if resource.Type == genDb.ResourceTypeVolume {
			ids = append(ids, resource.ID)
		}
	}
	return ids
}

// resourceEnvironmentKey names one resource in one environment.
type resourceEnvironmentKey struct {
	resourceID    uuid.UUID
	environmentID uuid.UUID
}

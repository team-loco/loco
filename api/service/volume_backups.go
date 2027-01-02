package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz/actions"
	genDb "github.com/team-loco/loco/api/gen/db"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/rpcerr"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var (
	errRestoreSource = rpcerr.NewCoded(
		connect.CodeFailedPrecondition, "the volume the backup was made from does not exist in this environment",
	)
	errRestoreMissing = rpcerr.NewCoded(
		connect.CodeFailedPrecondition, "the chosen backup no longer exists; choose another one",
	)
	errRestoreRegion = rpcerr.NewCoded(
		connect.CodeInvalidArgument, "a backup is restored in the region of the volume it was made from",
	)
	errRestoreSize = rpcerr.NewCoded(
		connect.CodeInvalidArgument, "the new volume must be at least as large as the one the backup was made from",
	)
	errRestoredFrom = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"a backup of this volume is still being restored; wait until it is, or delete the new volume for good first",
	)
	errBackupsOff    = rpcerr.NewCoded(connect.CodeFailedPrecondition, "the volume's region makes no backups")
	errBackupOffline = rpcerr.NewCoded(
		connect.CodeFailedPrecondition, "the volume's region is offline; ask for the backup once it is back",
	)
	errBackupNoDisk = rpcerr.NewCoded(connect.CodeFailedPrecondition, "the volume has no disk to back up")
	errRestoreOff   = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the region has no backup storage to restore from",
	)
)

// volumeBackupAnswerLimit is when a request ends without an answer from its region. A region that knows requests
// answers in less: it has VolumeBackupRequestLife to start the backup and about as long to make it.
const volumeBackupAnswerLimit = 3 * locoControllerV1.VolumeBackupRequestLife

// ListVolumeBackups returns the backups of a volume as its region last reported them.
func (s *ResourceServer) ListVolumeBackups(
	ctx context.Context,
	req *resourcev1.ListVolumeBackupsRequest,
) (*resourcev1.ListVolumeBackupsResponse, error) {
	target, err := s.volumeTarget(ctx, req.GetResourceId(), req.GetEnvironmentId(), actions.GetResource)
	if err != nil {
		return nil, err
	}
	row, err := s.queries.GetVolumeBackups(ctx, genDb.GetVolumeBackupsParams{
		VolumeID: target.resource.ID, EnvironmentID: target.env.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errVolumeMissing
	}
	if err != nil {
		return nil, fmt.Errorf("get volume backups: %w", err)
	}
	backups, err := decodeVolumeBackups(row.Report)
	if err != nil {
		return nil, err
	}
	// A report that changes nothing is not stored, and a cluster that is gone has no heartbeat.
	reportedAt := row.LastHeartbeat
	switch {
	case reportedAt == nil:
		reportedAt = row.ReportedAt
	case row.ReportedAt != nil && row.ReportedAt.After(*reportedAt):
		reportedAt = row.ReportedAt
	}
	return &resourcev1.ListVolumeBackupsResponse{
		Enabled: row.Enabled, Backups: backups, RegionReportedAt: optionalTimestamp(reportedAt),
		RequestedAt: optionalTimestamp(pendingBackupRequest(row.RequestedAt)),
	}, nil
}

// TriggerVolumeBackup asks the volume's region for one backup, unless one that someone asked for is pending.
func (s *ResourceServer) TriggerVolumeBackup(
	ctx context.Context,
	req *resourcev1.TriggerVolumeBackupRequest,
) (*resourcev1.TriggerVolumeBackupResponse, error) {
	target, err := s.volumeTarget(ctx, req.GetResourceId(), req.GetEnvironmentId(), actions.TriggerVolumeBackup)
	if err != nil {
		return nil, err
	}
	var requestedAt *time.Time
	err = s.changeVolume(ctx, target, func(_ pgx.Tx, qtx *genDb.Queries, volume lockedVolume) error {
		if activeErr := checkOrganizationActive(ctx, qtx, target.resource.ID); activeErr != nil {
			return activeErr
		}
		state, stateErr := qtx.GetVolumeBackups(ctx, genDb.GetVolumeBackupsParams{
			VolumeID: target.resource.ID, EnvironmentID: target.env.ID,
		})
		if stateErr != nil {
			return fmt.Errorf("get volume backups: %w", stateErr)
		}
		pending := pendingBackupRequest(state.RequestedAt)
		silent := state.LastHeartbeat == nil || time.Since(*state.LastHeartbeat) > s.clusterSilentAfter
		switch {
		case volume.VolumeDeleteAfter != nil:
			return errVolumeDeleting.Detail("%s", volume.Slug)
		case silent:
			return errBackupOffline.Detail("%s", volume.Region)
		case !state.Enabled:
			return errBackupsOff.Detail("%s", volume.Region)
		case volume.VolumeSizeGib == nil || *volume.VolumeSizeGib == 0:
			return errBackupNoDisk.Detail("%s", volume.Slug)
		case pending != nil:
			requestedAt = pending
			return nil
		}
		requested, requestErr := qtx.RequestVolumeBackup(ctx, genDb.RequestVolumeBackupParams{
			VolumeID: target.resource.ID, EnvironmentID: target.env.ID,
		})
		if requestErr != nil {
			return fmt.Errorf("request volume backup: %w", requestErr)
		}
		requestedAt = &requested.RequestedAt
		if notifyErr := notifyCluster(ctx, qtx, requested.ClusterID); notifyErr != nil {
			return notifyErr
		}
		return audit.Record(ctx, qtx, target.action(audit.VolumeBackupTriggered, nil))
	})
	if err != nil {
		return nil, err
	}
	return &resourcev1.TriggerVolumeBackupResponse{RequestedAt: optionalTimestamp(requestedAt)}, nil
}

// pendingBackupRequest is the time of a request that its region can still answer, nil for none.
func pendingBackupRequest(requestedAt *time.Time) *time.Time {
	if requestedAt == nil || time.Since(*requestedAt) > volumeBackupAnswerLimit {
		return nil
	}
	return requestedAt
}

// decodeVolumeBackups returns nil for a volume whose region has never reported.
func decodeVolumeBackups(report []byte) (*deploymentv1.VolumeBackups, error) {
	if report == nil {
		return nil, nil //nolint:nilnil // The response leaves it unset.
	}
	backups := &deploymentv1.VolumeBackups{}
	if err := protojson.Unmarshal(report, backups); err != nil {
		return nil, fmt.Errorf("decode volume backups: %w", err)
	}
	return backups, nil
}

// saveVolumeBackups stores what a region reports about the copies of one volume, nil when it reports nothing.
func saveVolumeBackups(
	ctx context.Context,
	qtx *genDb.Queries,
	placementID uuid.UUID,
	placement genDb.UpdatePlacementStatusRow,
	backups *deploymentv1.VolumeBackups,
) error {
	if backups == nil {
		return nil
	}
	report, err := protojson.Marshal(backups)
	if err != nil {
		return fmt.Errorf("encode volume backups: %w", err)
	}
	if err = qtx.SaveVolumeBackups(ctx, genDb.SaveVolumeBackupsParams{
		Report: report, ResourceID: placement.ResourceID, EnvironmentID: placement.EnvironmentID,
		PlacementID: placementID,
	}); err != nil {
		return fmt.Errorf("save volume backups: %w", err)
	}
	return nil
}

// checkVolumeRestore refuses a copy the region cannot restore to the new volume. Whoever may create a volume in the
// environment may change every volume it has, so the copied one needs no check of its own. It locks the copied
// volume, which orders the restore with the volume's deletion.
func (p *StoragePlacer) checkVolumeRestore(
	ctx context.Context,
	qtx *genDb.Queries,
	environmentID uuid.UUID,
	cluster genDb.ListEligibleClustersRow,
	spec *deploymentv1.VolumeSpec,
) error {
	sourceID := uuid.MustParse(spec.GetRestoreFrom().GetVolumeId())
	source, err := lockVolume(ctx, qtx, sourceID, environmentID, p.clusterSilentAfter)
	if errors.Is(err, errVolumeMissing) {
		return errRestoreSource
	}
	if err != nil {
		return err
	}
	switch {
	case source.spec.GetRegion() != cluster.Region:
		return errRestoreRegion.Detail("%s is in %s", source.Slug, source.spec.GetRegion())
	case spec.GetSizeGib() < source.spec.GetSizeGib():
		return errRestoreSize.Detail("%s is %d GiB", source.Slug, source.spec.GetSizeGib())
	case !cluster.VolumeBackups:
		return errRestoreOff.Detail("%s", cluster.Region)
	}
	row, err := qtx.GetVolumeBackups(
		ctx,
		genDb.GetVolumeBackupsParams{VolumeID: sourceID, EnvironmentID: environmentID},
	)
	if err != nil {
		return fmt.Errorf("get volume backups: %w", err)
	}
	backups, err := decodeVolumeBackups(row.Report)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(backups.GetBackups(), func(backup *deploymentv1.VolumeBackup) bool {
		return backup.GetId() == spec.GetRestoreFrom().GetBackupId()
	}) {
		return errRestoreMissing
	}
	return nil
}

// checkNotRestoredFrom keeps a volume and its backups until every volume that starts with one of them has its files.
// The cluster can learn of the deletion before it learns of the new volume. The caller holds the volume's lock.
func checkNotRestoredFrom(ctx context.Context, qtx *genDb.Queries, target volumeTarget) error {
	waiting, err := qtx.GetVolumeRestoredFrom(ctx, genDb.GetVolumeRestoredFromParams{
		EnvironmentID: target.env.ID, VolumeID: target.resource.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("find a volume restored from this one: %w", err)
	}
	return errRestoredFrom.Detail("%s waits for a backup of %s", waiting, target.resource.Slug)
}

// volumeStates is what volumes show besides their settings.
type volumeStates struct {
	users map[resourceEnvironmentKey]*resourcev1.VolumeUser
	// reported is the volumes whose region has reported their copies.
	reported map[resourceEnvironmentKey]bool
	// sizes holds the sizes clusters reported for the volumes' disks, in GiB.
	sizes map[resourceEnvironmentKey]*int32
	// mounted holds the volume each service or job mounts.
	mounted map[resourceEnvironmentKey]*resourcev1.AttachedVolume
}

func readVolumeStates(ctx context.Context, q genDb.Querier, resources []genDb.Resource) (volumeStates, error) {
	mounted, err := mountedVolumes(ctx, q, resources)
	if err != nil {
		return volumeStates{}, err
	}
	volumeIDs := volumeResourceIDs(resources)
	if len(volumeIDs) == 0 {
		return volumeStates{mounted: mounted}, nil
	}
	users, err := volumeUsers(ctx, q, volumeIDs)
	if err != nil {
		return volumeStates{}, err
	}
	rows, err := q.ListReportedVolumes(ctx, volumeIDs)
	if err != nil {
		return volumeStates{}, fmt.Errorf("list reported volumes: %w", err)
	}
	reported := make(map[resourceEnvironmentKey]bool, len(rows))
	for _, row := range rows {
		reported[resourceEnvironmentKey{row.ResourceID, row.EnvironmentID}] = true
	}
	sizeRows, err := q.ListReportedVolumeSizes(ctx, volumeIDs)
	if err != nil {
		return volumeStates{}, fmt.Errorf("list volume sizes: %w", err)
	}
	sizes := make(map[resourceEnvironmentKey]*int32, len(sizeRows))
	for _, row := range sizeRows {
		sizes[resourceEnvironmentKey{row.ResourceID, row.EnvironmentID}] = row.VolumeSizeGib
	}
	return volumeStates{users: users, reported: reported, sizes: sizes, mounted: mounted}, nil
}

// mountedVolumes names the volume each service or job among resources mounts in each environment.
func mountedVolumes(
	ctx context.Context,
	q genDb.Querier,
	resources []genDb.Resource,
) (map[resourceEnvironmentKey]*resourcev1.AttachedVolume, error) {
	var ids []uuid.UUID
	for _, res := range resources {
		if res.Type == genDb.ResourceTypeService || res.Type == genDb.ResourceTypeJob {
			ids = append(ids, res.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := q.ListMountedVolumes(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list mounted volumes: %w", err)
	}
	mounted := make(map[resourceEnvironmentKey]*resourcev1.AttachedVolume, len(rows))
	for _, row := range rows {
		mounted[resourceEnvironmentKey{row.ResourceID, row.EnvironmentID}] = &resourcev1.AttachedVolume{
			VolumeId:   row.VolumeID.String(),
			VolumeName: row.VolumeName,
		}
	}
	return mounted, nil
}

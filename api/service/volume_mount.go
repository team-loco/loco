package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/internal/regiontarget"
	"github.com/team-loco/loco/internal/rpcerr"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var (
	errVolumeTaken = rpcerr.NewCoded(
		connect.CodeFailedPrecondition, "another service or job uses the volume; detach it there first",
	)
	errVolumeRegion = rpcerr.NewCoded(
		connect.CodeFailedPrecondition, "a service or job with a volume runs only in the volume's region",
	)
	errVolumeNoRegion = rpcerr.NewCoded(
		connect.CodeFailedPrecondition, "the service or job has no region turned on; turn on the volume's region first",
	)
	errVolumeReplicas = rpcerr.NewCoded(
		connect.CodeFailedPrecondition, "a service with a volume runs exactly one replica without autoscaling",
	)
	errVolumeCluster = rpcerr.NewCoded(
		connect.CodeFailedPrecondition, "the cluster that holds the volume takes no deploys right now",
	)
	errVolumeVersion = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"the version to run has a different volume than the service or job has now; "+
			"attach or detach the volume in its settings first",
	)
	errVolumeBase = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"a deploy of an edited version keeps the volume, path and user of the settings; change them there",
	)
	errVolumeManaged = rpcerr.NewCoded(
		connect.CodeFailedPrecondition, "loco.yaml manages this service or job; set its volume in the file",
	)
)

// builtVolumeChanged is why a version that waited for its build does not run.
const builtVolumeChanged = "The volume of the service or job changed while this version waited for its build, so it " +
	"cannot run, not even with a redeploy. Start a new deploy. If loco.yaml manages the service or job, run loco deploy " +
	"or push a commit."

// deploymentVolume is the volume a service or job snapshot mounts, nil for none.
func deploymentVolume(spec *deploymentv1.DeploymentSpec) *deploymentv1.VolumeMount {
	return cmp.Or(spec.GetJob().GetVolume(), spec.GetService().GetVolume())
}

// lowerVolumeID writes the mount's volume ID the way Loco stores and compares IDs.
func lowerVolumeID(mount *deploymentv1.VolumeMount) {
	if mount != nil {
		mount.VolumeId = strings.ToLower(mount.GetVolumeId())
	}
}

// placementVolume is mount as a placement carries it.
func placementVolume(mount *deploymentv1.VolumeMount) *locoControllerV1.VolumeMount {
	if mount == nil {
		return nil
	}
	return &locoControllerV1.VolumeMount{VolumeID: mount.GetVolumeId(), Path: mount.GetPath(), User: mount.User}
}

// settleVolume completes the volume of a requested deployment. A deploy that names none keeps the
// attached one, and one that names another needs write access to it. Only loco.yaml changes the volume of
// a resource it manages. A deploy of an edited version cannot change it, and a redeploy or rollback must run with the
// volume its source had.
func settleVolume(
	ctx context.Context,
	authorizer *authz.Authorizer,
	config genDb.ResourceEnvironment,
	spec *deploymentv1.DeploymentSpec,
	d deploymentRequest,
) error {
	run, err := decodeRun(config.Run)
	if err != nil {
		return err
	}
	attached, requested := run.GetVolume(), deploymentVolume(spec)
	lowerVolumeID(requested)
	if d.source != nil {
		if requested.GetVolumeId() != attached.GetVolumeId() {
			return errVolumeVersion
		}
		return nil
	}
	changes := requested != nil && !proto.Equal(requested, attached)
	if changes && d.req.GetBaseDeploymentId() != "" {
		return errVolumeBase
	}
	if changes && d.resource.Partial != nil {
		return errVolumeManaged
	}
	if requested != nil || d.setsRun {
		return authorizeAttach(ctx, authorizer, attached, requested)
	}
	if job := spec.GetJob(); job != nil {
		job.Volume = attached
		return nil
	}
	spec.GetService().Volume = attached
	return nil
}

// authorizeAttach requires write access to a volume the service or job does not have yet: its
// container reads and changes the volume's files.
func authorizeAttach(
	ctx context.Context, authorizer *authz.Authorizer, attached, requested *deploymentv1.VolumeMount,
) error {
	if requested == nil || requested.GetVolumeId() == attached.GetVolumeId() {
		return nil
	}
	volumeID, err := parseID("volume_id", requested.GetVolumeId())
	if err != nil {
		return err
	}
	return authorizeVisible(ctx, authorizer, actions.New(actions.UpdateResource, volumeID), ErrResourceNotFound)
}

// deploymentTargets picks the cluster each region deploys to: the one that holds the volume the
// deployment mounts, or without a volume the region's own.
func deploymentTargets(
	ctx context.Context,
	qtx *genDb.Queries,
	clusters []genDb.ListEligibleClustersRow,
	environmentID uuid.UUID,
	mount *deploymentv1.VolumeMount,
	regions []string,
	platform string,
	silentAfter time.Duration,
) ([]placementTarget, error) {
	if mount == nil {
		return placementTargets(clusters, regions, platform)
	}
	volumeID, err := parseID("volume_id", mount.GetVolumeId())
	if err != nil {
		return nil, err
	}
	volume, err := lockVolume(ctx, qtx, volumeID, environmentID, silentAfter)
	if err != nil {
		return nil, err
	}
	if volume.VolumeDeleteAfter != nil {
		return nil, errVolumeDeleting.Detail("%s", volume.Slug)
	}
	if len(regions) == 0 {
		return nil, errVolumeNoRegion.Detail("%s is in %s", volume.Slug, volume.Region)
	}
	if !slices.Equal(regions, []string{volume.Region}) {
		return nil, errVolumeRegion.Detail("%s is in %s", volume.Slug, volume.Region)
	}
	if !volume.ClusterAvailable || volume.ClusterID == nil {
		return nil, errVolumeCluster.Detail("%s is in %s", volume.Slug, volume.Region)
	}
	return []placementTarget{{region: volume.Region, clusterID: *volume.ClusterID}}, nil
}

// syncVolumeMount makes mount the volume attached to the resource in the environment, nil for none.
func syncVolumeMount(
	ctx context.Context,
	qtx *genDb.Queries,
	resourceID, environmentID uuid.UUID,
	mount *deploymentv1.VolumeMount,
) error {
	if mount == nil {
		if err := qtx.DetachVolume(ctx, genDb.DetachVolumeParams{
			ResourceID: resourceID, EnvironmentID: environmentID,
		}); err != nil {
			return fmt.Errorf("detach volume: %w", err)
		}
		return nil
	}
	volumeID, err := parseID("volume_id", mount.GetVolumeId())
	if err != nil {
		return err
	}
	current, err := attachedVolume(ctx, qtx, resourceID, environmentID)
	if err != nil {
		return err
	}
	if current != nil && current.VolumeID == volumeID {
		return nil
	}
	attached, err := qtx.AttachVolume(ctx, genDb.AttachVolumeParams{
		ResourceID: resourceID, EnvironmentID: environmentID, VolumeID: volumeID,
	})
	if isUniqueViolation(err, pgVolumeMountUnique) {
		return errVolumeTaken
	}
	if err != nil {
		return fmt.Errorf("attach volume: %w", err)
	}
	if attached == 0 {
		volume, lockErr := lockVolume(ctx, qtx, volumeID, environmentID, 0)
		if lockErr != nil {
			return lockErr
		}
		return errVolumeDeleting.Detail("%s", volume.Slug)
	}
	// AttachVolume holds the volume's lock, so no other service or job takes it after this read.
	holder, err := findVolumeHolder(ctx, qtx, volumeID, environmentID, resourceID)
	if err != nil {
		return err
	}
	return attachRefusal(holder)
}

// findVolumeHolder is volumeHolder for one environment's volume as the database has it.
func findVolumeHolder(
	ctx context.Context, q genDb.Querier, volumeID, environmentID, except uuid.UUID,
) (*genDb.ListVolumeUsersRow, error) {
	users, err := q.ListVolumeUsers(ctx, []uuid.UUID{volumeID})
	if err != nil {
		return nil, fmt.Errorf("list volume users: %w", err)
	}
	return volumeHolder(slices.DeleteFunc(users, func(user genDb.ListVolumeUsersRow) bool {
		return user.EnvironmentID != environmentID
	}), volumeID, except), nil
}

// volumeHolder is the service or job other than except that has the volume or whose older version still runs
// with it, nil for none. users are of one environment, the one that has the volume first.
func volumeHolder(users []genDb.ListVolumeUsersRow, volumeID, except uuid.UUID) *genDb.ListVolumeUsersRow {
	index := slices.IndexFunc(users, func(user genDb.ListVolumeUsersRow) bool {
		return user.VolumeID == volumeID && user.ID != except
	})
	if index < 0 {
		return nil
	}
	return &users[index]
}

// attachedTo reports whether the service or job has the volume.
func attachedTo(users []genDb.ListVolumeUsersRow, volumeID, resourceID uuid.UUID) bool {
	return slices.ContainsFunc(users, func(user genDb.ListVolumeUsersRow) bool {
		attached := user.Attached && user.VolumeID == volumeID
		return attached && user.ID == resourceID
	})
}

// attachRefusal is why another service or job cannot have the holder's volume, nil without a holder.
func attachRefusal(holder *genDb.ListVolumeUsersRow) error {
	switch {
	case holder == nil:
		return nil
	case holder.Attached:
		return errVolumeTaken.Detail("%s has it", holder.Slug)
	default:
		return errVolumeHeld.Detail("%s runs with it", holder.Slug)
	}
}

// deleteRefusal is why the holder's volume cannot be deleted, nil without a holder.
func deleteRefusal(holder *genDb.ListVolumeUsersRow, volume string) error {
	switch {
	case holder == nil:
		return nil
	case holder.Attached:
		return errVolumeInUse.Detail("%s uses %s", holder.Slug, volume)
	default:
		return errVolumeHeld.Detail("%s runs with %s", holder.Slug, volume)
	}
}

// attachedVolume is the volume attached to the resource in the environment, nil for none.
func attachedVolume(
	ctx context.Context, q genDb.Querier, resourceID, environmentID uuid.UUID,
) (*genDb.GetAttachedVolumeRow, error) {
	volume, err := q.GetAttachedVolume(ctx, genDb.GetAttachedVolumeParams{
		ResourceID: resourceID, EnvironmentID: environmentID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get attached volume: %w", err)
	}
	return &volume, nil
}

// versionVolume is the volume attached to the resource, nil for none. It fails with errVolumeVersion when the
// version mounts another one.
func versionVolume(
	ctx context.Context, q genDb.Querier, resourceID, environmentID uuid.UUID, spec *deploymentv1.DeploymentSpec,
) (*genDb.GetAttachedVolumeRow, error) {
	volume, err := attachedVolume(ctx, q, resourceID, environmentID)
	if err != nil {
		return nil, err
	}
	mounted := deploymentVolume(spec).GetVolumeId()
	if volume == nil {
		if mounted != "" {
			return nil, errVolumeVersion
		}
		return nil, nil
	}
	if mounted != volume.VolumeID.String() {
		return nil, errVolumeVersion.Detail("%s is attached", volume.Slug)
	}
	return volume, nil
}

// checkVolumeVersion refuses a version that would run without the volume attached to its resource,
// with another one, anywhere but on the volume's cluster, as more than one replica, or with an image that
// keeps files outside the volume.
func checkVolumeVersion(
	ctx context.Context,
	q genDb.Querier,
	resourceID, environmentID uuid.UUID,
	spec *deploymentv1.DeploymentSpec,
	targets []placementTarget,
) error {
	volume, err := versionVolume(ctx, q, resourceID, environmentID, spec)
	if err != nil || volume == nil {
		return err
	}
	if !slices.Equal(targets, []placementTarget{{region: volume.Region, clusterID: volume.ClusterID}}) {
		return errVolumeRegion.Detail("%s is in %s", volume.Slug, volume.Region)
	}
	target := spec.GetService().GetRegions()[volume.Region]
	if target != nil && !oneReplica(target.GetMinReplicas(), target.GetMaxReplicas(), target.GetScalers()) {
		return errVolumeReplicas
	}
	return checkImageVolumes(ctx, q, deploymentBuild(spec), deploymentVolume(spec))
}

// checkVolumeSettings refuses stored region settings that a service or job with a volume cannot
// deploy with: any region but the volume's, or more than one replica. One with every region disabled is
// stopped and keeps its volume.
func checkVolumeSettings(
	ctx context.Context,
	q genDb.Querier,
	resourceID, environmentID uuid.UUID,
	defaults servicedefaults.Defaults,
) error {
	volume, err := attachedVolume(ctx, q, resourceID, environmentID)
	if err != nil || volume == nil {
		return err
	}
	spec, err := converter.DeserializeResourceSpec(volume.UserSpec, volume.UserType)
	if err != nil {
		return fmt.Errorf("decode resource environment spec: %w", err)
	}
	regions := spec.GetService().GetRegions()
	if job := spec.GetJob(); job != nil {
		regions = job.GetRegions()
	}
	enabled := regiontarget.Enabled(regions)
	if len(enabled) == 0 {
		return nil
	}
	if !slices.Equal(enabled, []string{volume.Region}) {
		return errVolumeRegion.Detail("%s is in %s", volume.Slug, volume.Region)
	}
	if spec.GetJob() != nil {
		return nil
	}
	size := defaults.Fill(regions[volume.Region], nil)
	if !oneReplica(size.MinReplicas, size.MaxReplicas, size.Scalers) {
		return errVolumeReplicas
	}
	return nil
}

func oneReplica(minReplicas, maxReplicas int32, scalers *deploymentv1.Scalers) bool {
	return minReplicas == 1 && maxReplicas == 1 && !scalers.GetEnabled()
}

// addVolumeChanges adds to changes what a save of run settings changes of the attached volume, which
// it names by its slug.
func addVolumeChanges(
	changes map[string]audit.Change,
	before, after *deploymentv1.VolumeMount,
	detached, attached *genDb.GetAttachedVolumeRow,
) {
	slug := func(volume *genDb.GetAttachedVolumeRow) string {
		if volume == nil {
			return ""
		}
		return volume.Slug
	}
	was := map[string]any{"volume": slug(detached), "volume.path": before.GetPath(), "volume.user": before.GetUser()}
	is := map[string]any{"volume": slug(attached), "volume.path": after.GetPath(), "volume.user": after.GetUser()}
	for field, change := range audit.Diff(was, is) {
		if change.Before != change.After {
			changes[field] = change
		}
	}
}

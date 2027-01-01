package service

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/audit"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/configplan"
)

// storeVolumeSize stores the size of the volume the caller locked.
func storeVolumeSize(
	ctx context.Context, qtx *genDb.Queries, target volumeTarget, volume lockedVolume, sizeGiB int32,
) error {
	spec := proto.CloneOf(volume.spec)
	spec.SizeGib = sizeGiB
	specJSON, err := deploymentSpecJSON(spec)
	if err != nil {
		return err
	}
	if _, err = qtx.UpsertResourceEnvironment(ctx, genDb.UpsertResourceEnvironmentParams{
		ResourceID: target.resource.ID, EnvironmentID: target.env.ID, WorkspaceID: target.resource.WorkspaceID,
		Spec: specJSON, SpecVersion: specVersion,
	}); err != nil {
		return fmt.Errorf("store volume size: %w", err)
	}
	return nil
}

// raiseVolumeSize stores the size a cluster reported for a volume's disk when the stored one is smaller, also
// past the organization's limit: the cluster does not take a disk's size back.
func (s *AgentServer) raiseVolumeSize(ctx context.Context, resourceID, environmentID uuid.UUID) error {
	silentAfter := ClusterSilentAfter(s.heartbeatInterval)
	// A volume needs none of the bucket settings.
	placer := NewStoragePlacer(s.queries, s.config.ServiceDefaults, silentAfter, s.config.CountLimits, BucketConfig{})
	ctx = audit.WithSystem(ctx)
	return withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if _, err := lockEnvironment(ctx, qtx, environmentID); err != nil {
			return err
		}
		if err := lockResource(ctx, qtx, resourceID); err != nil {
			return err
		}
		volume, err := lockVolume(ctx, qtx, resourceID, environmentID, silentAfter)
		if err != nil {
			return err
		}
		before := volume.spec.GetSizeGib()
		size := configplan.MinVolumeSize(volume.VolumeSizeGib, before)
		if size <= before {
			return nil
		}
		resource, err := qtx.GetResourceByID(ctx, resourceID)
		if err != nil {
			return fmt.Errorf("get volume: %w", err)
		}
		target := volumeTarget{resource: resource, env: genDb.Environment{ID: environmentID}}
		if err = storeVolumeSize(ctx, qtx, target, volume, size); err != nil {
			return err
		}
		if _, err = placer.replaceStorage(ctx, qtx, resource, environmentID); err != nil {
			return err
		}
		updated := target.action(audit.ResourceUpdated, nil)
		updated.Changes = audit.Diff(map[string]any{fieldVolumeSize: before}, map[string]any{fieldVolumeSize: size})
		if err = audit.Record(ctx, qtx, updated); err != nil {
			return err
		}
		return bumpEnvironmentRevision(ctx, qtx, environmentID)
	})
}

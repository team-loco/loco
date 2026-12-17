package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	genDb "github.com/team-loco/loco/api/gen/db"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var errPlacementSpecMissing = errors.New("placement spec is missing")

func placePlacement(
	ctx context.Context,
	qtx *genDb.Queries,
	params genDb.UpsertPlacementParams,
) error {
	previous, err := qtx.ListDisplacedDeployments(ctx, genDb.ListDisplacedDeploymentsParams{
		ResourceID:       params.ResourceID,
		EnvironmentID:    params.EnvironmentID,
		Region:           params.Region,
		NextDeploymentID: params.DeploymentID,
	})
	if err != nil {
		return err
	}
	regional, err := qtx.ListOtherRegionPlacements(ctx, genDb.ListOtherRegionPlacementsParams{
		ResourceID:    params.ResourceID,
		EnvironmentID: params.EnvironmentID,
		ClusterID:     params.ClusterID,
		Region:        params.Region,
	})
	if err != nil {
		return err
	}
	for _, oldCluster := range regional {
		if finishErr := qtx.FinishPlacementRegions(ctx, genDb.FinishPlacementRegionsParams{
			ResourceID: params.ResourceID, EnvironmentID: params.EnvironmentID, ClusterID: oldCluster,
			NextDeploymentID: params.DeploymentID,
		}); finishErr != nil {
			return finishErr
		}
	}
	retired, err := qtx.RetireOtherRegionPlacements(ctx, genDb.RetireOtherRegionPlacementsParams{
		ResourceID:    params.ResourceID,
		EnvironmentID: params.EnvironmentID,
		Region:        params.Region,
		ClusterID:     params.ClusterID,
	})
	if err != nil {
		return fmt.Errorf("retire previous placements: %w", err)
	}
	removed := make([]genDb.MarkPlacementDeletedRow, 0, len(retired))
	for _, row := range retired {
		removed = append(removed, genDb.MarkPlacementDeletedRow(row))
	}
	if notifyErr := notifyRemovedPlacements(ctx, qtx, params.ResourceID, removed); notifyErr != nil {
		return notifyErr
	}
	existing, readErr := qtx.GetResourceEnvironmentPlacement(ctx, genDb.GetResourceEnvironmentPlacementParams{
		ResourceID: params.ResourceID, EnvironmentID: params.EnvironmentID, ClusterID: params.ClusterID,
	})
	if readErr != nil && !errors.Is(readErr, pgx.ErrNoRows) {
		return fmt.Errorf("read placement restart time: %w", readErr)
	}
	if existing.RestartedAt != nil {
		params.RestartTime = placementRestartTime(*existing.RestartedAt)
	}
	if finishErr := qtx.FinishPlacementRegions(ctx, genDb.FinishPlacementRegionsParams{
		ResourceID: params.ResourceID, EnvironmentID: params.EnvironmentID, ClusterID: params.ClusterID,
		NextDeploymentID: params.DeploymentID,
	}); finishErr != nil {
		return finishErr
	}
	placement, err := qtx.UpsertPlacement(ctx, params)
	if err != nil {
		return fmt.Errorf("upsert placement: %w", err)
	}
	if err := finishDisplaced(ctx, qtx, previous, params.DeploymentID); err != nil {
		return err
	}
	window := genDb.OpenPlacementWindowParams{
		ResourceID:    params.ResourceID,
		EnvironmentID: params.EnvironmentID,
		ClusterID:     params.ClusterID,
	}
	if err := qtx.OpenPlacementWindow(ctx, window); err != nil {
		return fmt.Errorf("open placement window: %w", err)
	}
	clusterID := params.ClusterID.String()
	if err := qtx.NotifyClusterPlacements(ctx, clusterID); err != nil {
		return fmt.Errorf("notify placements: %w", err)
	}
	slog.InfoContext(ctx, "placement updated",
		"placement_id", placement.ID,
		"revision", placement.DesiredRevision,
		"cluster_id", params.ClusterID,
		"resource_id", params.ResourceID,
	)
	return nil
}

func removePlacement(ctx context.Context, qtx *genDb.Queries, resourceID, environmentID, clusterID uuid.UUID) error {
	if finishErr := qtx.FinishPlacementRegions(ctx, genDb.FinishPlacementRegionsParams{
		ResourceID: resourceID, EnvironmentID: environmentID, ClusterID: clusterID,
	}); finishErr != nil {
		return finishErr
	}
	removed, err := qtx.MarkPlacementDeleted(ctx, genDb.MarkPlacementDeletedParams{
		ResourceID:    resourceID,
		EnvironmentID: environmentID,
		ClusterID:     clusterID,
	})
	if err != nil {
		return fmt.Errorf("mark placement deleted: %w", err)
	}
	return notifyRemovedPlacements(ctx, qtx, resourceID, removed)
}

func removeResourcePlacements(ctx context.Context, qtx *genDb.Queries, resourceID uuid.UUID) error {
	rows, err := qtx.MarkResourcePlacementsDeleted(ctx, resourceID)
	if err != nil {
		return fmt.Errorf("mark resource placements deleted: %w", err)
	}
	removed := make([]genDb.MarkPlacementDeletedRow, 0, len(rows))
	for _, row := range rows {
		removed = append(removed, genDb.MarkPlacementDeletedRow(row))
	}
	return notifyRemovedPlacements(ctx, qtx, resourceID, removed)
}

func notifyRemovedPlacements(
	ctx context.Context,
	qtx *genDb.Queries,
	resourceID uuid.UUID,
	removed []genDb.MarkPlacementDeletedRow,
) error {
	for _, placement := range removed {
		if err := qtx.FinishUnstartedJobRuns(ctx, placement.ID); err != nil {
			return fmt.Errorf("finish unstarted job runs: %w", err)
		}
		window := genDb.ClosePlacementWindowParams{
			ResourceID: resourceID,
			ClusterID:  placement.ClusterID,
		}
		if err := qtx.ClosePlacementWindow(ctx, window); err != nil {
			return fmt.Errorf("close placement window: %w", err)
		}
		clusterID := placement.ClusterID.String()
		if err := qtx.NotifyClusterPlacements(ctx, clusterID); err != nil {
			return fmt.Errorf("notify placements: %w", err)
		}
		slog.InfoContext(ctx, "placement marked for deletion",
			"placement_id", placement.ID,
			"revision", placement.DesiredRevision,
			"cluster_id", placement.ClusterID,
			"resource_id", resourceID,
		)
	}
	return nil
}

// renamePlacements writes the resource's slug into each of its live placements, so its clusters
// rename its private Service without a new deployment.
func renamePlacements(ctx context.Context, qtx *genDb.Queries, resource genDb.Resource) error {
	environments, err := qtx.ListWorkspaceEnvironments(ctx, genDb.ListWorkspaceEnvironmentsParams{
		WorkspaceID: resource.WorkspaceID, IncludePreviews: true,
	})
	if err != nil {
		return fmt.Errorf("list rename environments: %w", err)
	}
	for _, environment := range environments {
		key := genDb.ListResourceEnvironmentPlacementsParams{ResourceID: resource.ID, EnvironmentID: environment.ID}
		placements, err := qtx.ListResourceEnvironmentPlacements(ctx, key)
		if err != nil {
			return fmt.Errorf("list rename placements: %w", err)
		}
		for _, placement := range placements {
			payload, err := decodePlacement(placement)
			if err != nil {
				return err
			}
			if payload.AppSpec.Slug == resource.Slug {
				continue
			}
			payload.AppSpec.Slug = resource.Slug
			if err := rewritePlacement(ctx, qtx, placement, payload); err != nil {
				return err
			}
		}
	}
	return nil
}

func decodePlacement(placement genDb.Placement) (locoControllerV1.PlacementPayload, error) {
	var payload locoControllerV1.PlacementPayload
	if err := json.Unmarshal(placement.DesiredSpec, &payload); err != nil {
		return payload, fmt.Errorf("decode placement %s: %w", placement.ID, err)
	}
	if payload.AppSpec == nil {
		return payload, fmt.Errorf("placement %s: %w", placement.ID, errPlacementSpecMissing)
	}
	return payload, nil
}

// rewritePlacement stores a changed payload as the placement's next desired revision.
func rewritePlacement(
	ctx context.Context,
	qtx *genDb.Queries,
	placement genDb.Placement,
	payload locoControllerV1.PlacementPayload,
) error {
	desired, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode placement %s: %w", placement.ID, err)
	}
	return storePlacementSpec(ctx, qtx, placement, desired)
}

func storePlacementSpec(ctx context.Context, qtx *genDb.Queries, placement genDb.Placement, desired []byte) error {
	revision, err := qtx.RewritePlacementSpec(
		ctx,
		genDb.RewritePlacementSpecParams{ID: placement.ID, ClusterID: placement.ClusterID, DesiredSpec: desired},
	)
	if err != nil {
		return fmt.Errorf("rewrite placement: %w", err)
	}
	if err := notifyCluster(ctx, qtx, placement.ClusterID); err != nil {
		return err
	}
	slog.InfoContext(ctx, "placement updated", "placement_id", placement.ID, "revision", revision,
		"cluster_id", placement.ClusterID, "resource_id", placement.ResourceID)
	return nil
}

func finishDisplaced(
	ctx context.Context,
	qtx *genDb.Queries,
	previous []genDb.Deployment,
	nextDeploymentID *uuid.UUID,
) error {
	for _, before := range previous {
		change, err := finishDeploymentTransition(ctx, qtx, before)
		if err != nil {
			return err
		}
		supersededWithoutCancel := change.Status == genDb.DeploymentStatusCanceled && before.CanceledByAuditID == nil &&
			nextDeploymentID != nil
		if supersededWithoutCancel {
			if err := recordSupersededCancel(ctx, qtx, before.ID, *nextDeploymentID); err != nil {
				return err
			}
		}
	}
	return nil
}

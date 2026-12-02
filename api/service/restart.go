package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func (s *ResourceServer) RestartResource(
	ctx context.Context,
	req *resourcev1.RestartResourceRequest,
) (*resourcev1.RestartResourceResponse, error) {
	resourceID, err := parseID("resource_id", req.GetResourceId())
	if err != nil {
		return nil, err
	}
	if err = authorize(ctx, s.authz, actions.RestartResource, resourceID); err != nil {
		return nil, err
	}
	environmentID, err := parseID("environment_id", req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	res, err := s.queries.GetResourceByID(ctx, resourceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrResourceNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get resource: %w", err)
	}
	if res.Type == genDb.ResourceTypeCron {
		return nil, errCronRestart
	}
	if res.Type != genDb.ResourceTypeService {
		return nil, errOnlyServiceResources
	}
	env, err := s.queries.GetEnvironmentByID(ctx, environmentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrEnvironmentNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get environment: %w", err)
	}
	if env.WorkspaceID != res.WorkspaceID {
		return nil, ErrEnvironmentNotFound
	}
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		if lockErr := ensureOrganizationActive(ctx, qtx, resourceID); lockErr != nil {
			return lockErr
		}
		if _, lockErr := lockEnvironment(ctx, qtx, environmentID); lockErr != nil {
			return lockErr
		}
		if lockErr := lockResource(ctx, qtx, resourceID); lockErr != nil {
			return lockErr
		}
		restartedAt, timeErr := qtx.GetRestartTime(ctx)
		if timeErr != nil {
			return fmt.Errorf("read restart time: %w", timeErr)
		}
		before, readErr := qtx.ListPlacedDeploymentsForRestart(ctx, genDb.ListPlacedDeploymentsForRestartParams{
			ResourceID: resourceID, EnvironmentID: environmentID, Region: req.GetRegion(),
		})
		if readErr != nil {
			return readErr
		}
		previous := make(map[uuid.UUID]genDb.Deployment)
		for _, row := range before {
			previous[row.ID] = row
		}
		// The restart time reaches the pod template, so it rolls replicas without changing the
		// deployment ID.
		clusters, restartErr := qtx.RestartResourcePlacements(ctx, genDb.RestartResourcePlacementsParams{
			ResourceID:    resourceID,
			EnvironmentID: environmentID,
			Region:        req.GetRegion(),
			RestartTime:   placementRestartTime(restartedAt),
		})
		if restartErr != nil {
			return fmt.Errorf("restart placements: %w", restartErr)
		}
		if len(clusters) == 0 {
			if req.GetRegion() != "" {
				return errNoDeploymentInRegion.Detail("%s", req.GetRegion())
			}
			return errNoActiveDeployment
		}
		for _, restarted := range clusters {
			if notifyErr := notifyCluster(ctx, qtx, restarted.ClusterID); notifyErr != nil {
				return notifyErr
			}
			if restarted.DeploymentID == nil {
				continue
			}
			if _, recomputeErr := finishDeploymentTransition(
				ctx,
				qtx,
				previous[*restarted.DeploymentID],
			); recomputeErr != nil {
				return fmt.Errorf("recompute restarted deployment: %w", recomputeErr)
			}
		}
		data := map[string]any{events.FieldEnvironmentID: environmentID.String()}
		if req.Region != nil {
			data[events.FieldRegion] = req.GetRegion()
		}
		return audit.Record(ctx, qtx, audit.Action{
			Name: audit.ResourceRestarted, WorkspaceID: &res.WorkspaceID, EnvironmentID: &environmentID,
			Target: audit.Target{Type: events.SubjectResource, ID: &resourceID, Name: res.Name}, Data: data,
		})
	})
	if err != nil {
		return nil, err
	}
	return &resourcev1.RestartResourceResponse{}, nil
}

func placementRestartTime(at time.Time) string {
	return at.UTC().Format(time.RFC3339Nano)
}

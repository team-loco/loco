package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/converter"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

var errDeploymentFinished = rpcerr.NewCoded(
	connect.CodeFailedPrecondition,
	"the deployment finished or already runs in every region; roll back or redeploy instead",
)

// CancelDeployment stops a building or rolling-out deployment and records who canceled it. With
// rollback_finished_regions it also deploys, to each region the deployment already runs, the
// version that region ran before.
func (s *DeploymentServer) CancelDeployment(
	ctx context.Context,
	req *deploymentv1.CancelDeploymentRequest,
) (*deploymentv1.CancelDeploymentResponse, error) {
	deploymentID := uuid.MustParse(req.GetDeploymentId())
	deployment, err := s.queries.GetDeploymentByID(ctx, deploymentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrDeploymentNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get deployment: %w", err)
	}
	required := actions.New(actions.CancelDeployment, deployment.ResourceID)
	if authErr := authorizeVisible(ctx, s.authz, required, ErrDeploymentNotFound); authErr != nil {
		return nil, authErr
	}
	var rollbacks []uuid.UUID
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		resource, getErr := qtx.GetResourceByID(ctx, deployment.ResourceID)
		if getErr != nil {
			return fmt.Errorf("get resource: %w", getErr)
		}
		if storageErr := rejectStorage(resource, errBucketDeploy, errVolumeDeploy); storageErr != nil {
			return storageErr
		}
		var rollback *limits.Effective
		if req.GetRollbackFinishedRegions() {
			if lockErr := lockOrganization(ctx, qtx, resource.WorkspaceID); lockErr != nil {
				return lockErr
			}
			_, counts, limitsErr := workspaceLimits(ctx, qtx, s.counts, resource.WorkspaceID)
			if limitsErr != nil {
				return limitsErr
			}
			rollback = &counts
		}
		if _, lockErr := lockEnvironment(ctx, qtx, deployment.EnvironmentID); lockErr != nil {
			return lockErr
		}
		if lockErr := lockResource(ctx, qtx, resource.ID); lockErr != nil {
			return lockErr
		}
		var cancelErr error
		rollbacks, cancelErr = s.cancelDeployment(
			ctx, qtx, resource, deploymentID, rollback,
		)
		return cancelErr
	})
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(rollbacks))
	for _, id := range rollbacks {
		ids = append(ids, id.String())
	}
	return &deploymentv1.CancelDeploymentResponse{RollbackDeploymentIds: ids}, nil
}

// GetDeploymentCancelImpact lists the regions a building or rolling-out deployment already runs,
// with the deployment each ran before.
func (s *DeploymentServer) GetDeploymentCancelImpact(
	ctx context.Context,
	req *deploymentv1.GetDeploymentCancelImpactRequest,
) (*deploymentv1.GetDeploymentCancelImpactResponse, error) {
	deploymentID := uuid.MustParse(req.GetDeploymentId())
	deployment, err := s.queries.GetDeploymentByID(ctx, deploymentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrDeploymentNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get deployment: %w", err)
	}
	required := actions.New(actions.GetDeployment, deployment.ResourceID)
	if authErr := authorizeVisible(ctx, s.authz, required, ErrDeploymentNotFound); authErr != nil {
		return nil, authErr
	}
	if !inFlight(deployment) {
		return nil, errDeploymentFinished
	}
	finished := []*deploymentv1.FinishedRegion{}
	err = readSnapshot(ctx, s.db, func(tx pgx.Tx) error {
		q := genDb.New(tx)
		placements, readErr := q.ListDeploymentPlacements(ctx, deploymentID)
		if readErr != nil {
			return fmt.Errorf("list deployment placements: %w", readErr)
		}
		var withPrevious []regionPrevious
		for _, placement := range finishedPlacements(placements) {
			region := &deploymentv1.FinishedRegion{Region: placement.Region}
			previous, prevErr := q.PreviousLiveDeploymentForCluster(
				ctx,
				genDb.PreviousLiveDeploymentForClusterParams{
					DeploymentID: deploymentID, ClusterID: placement.ClusterID,
				},
			)
			if prevErr != nil && !errors.Is(prevErr, pgx.ErrNoRows) {
				return fmt.Errorf("find previous deployment in %s: %w", placement.Region, prevErr)
			}
			if prevErr == nil {
				view, viewErr := q.GetDeploymentView(ctx, previous.ID)
				if viewErr != nil {
					return fmt.Errorf("get previous deployment %s: %w", previous.ID, viewErr)
				}
				withPrevious = append(withPrevious, regionPrevious{region: region, view: view})
			}
			finished = append(finished, region)
		}
		views := make([]genDb.GetDeploymentViewRow, len(withPrevious))
		for i, pair := range withPrevious {
			views[i] = pair.view
		}
		previousDeployments, readErr := deploymentsToProto(ctx, q, views)
		if readErr != nil {
			return readErr
		}
		for i, pair := range withPrevious {
			pair.region.Previous = previousDeployments[i]
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &deploymentv1.GetDeploymentCancelImpactResponse{FinishedRegions: finished}, nil
}

// regionPrevious is a finished region and the view row of the deployment it ran before.
type regionPrevious struct {
	region *deploymentv1.FinishedRegion
	view   genDb.GetDeploymentViewRow
}

// inFlight is whether a deployment can still be canceled: building, deploying, or serving without
// ever having been ready.
func inFlight(deployment genDb.Deployment) bool {
	switch deployment.Status {
	case genDb.DeploymentStatusBuilding, genDb.DeploymentStatusDeploying:
		return true
	case genDb.DeploymentStatusRunning, genDb.DeploymentStatusDegraded:
		return deployment.StartedAt == nil
	default:
		return false
	}
}

// unstartedStatuses are where a placement whose revision was never deployed can be canceled.
var unstartedStatuses = []genDb.PlacementStatus{
	genDb.PlacementStatusPending,
	genDb.PlacementStatusDeploying,
	genDb.PlacementStatusRunning,
	genDb.PlacementStatusDegraded,
}

// finishedPlacements are the regions that already run the deployment and keep it on a cancel.
func finishedPlacements(placements []genDb.DeploymentRegion) []genDb.DeploymentRegion {
	var finished []genDb.DeploymentRegion
	for _, placement := range placements {
		if placement.StartedAt != nil && slices.Contains(placementLiveStatuses, placement.Status) {
			finished = append(finished, placement)
		}
	}
	return finished
}

func (s *DeploymentServer) cancelDeployment(
	ctx context.Context,
	qtx *genDb.Queries,
	resource genDb.Resource,
	deploymentID uuid.UUID,
	rollback *limits.Effective,
) ([]uuid.UUID, error) {
	deployment, err := qtx.GetDeploymentByID(ctx, deploymentID)
	if err != nil {
		return nil, fmt.Errorf("read deployment: %w", err)
	}
	if !inFlight(deployment) {
		return nil, errDeploymentFinished
	}
	placements, err := qtx.ListDeploymentPlacements(ctx, deploymentID)
	if err != nil {
		return nil, fmt.Errorf("list deployment placements: %w", err)
	}
	render, err := newPlacementRenderer(ctx, qtx, resource, deployment.EnvironmentID, s.defaults)
	if err != nil {
		return nil, err
	}
	finished := finishedPlacements(placements)
	reverted, kept := []string{}, []string{}
	for _, placement := range finished {
		kept = append(kept, placement.Region)
	}
	for _, placement := range placements {
		if placement.StartedAt != nil {
			continue
		}
		if !slices.Contains(unstartedStatuses, placement.Status) {
			continue
		}
		if placement.Status == genDb.PlacementStatusPending {
			if finishErr := qtx.FinishPendingRegion(ctx, genDb.FinishPendingRegionParams{
				DeploymentID: &deploymentID, ClusterID: placement.ClusterID,
				Outcome: genDb.PlacementStatusCanceled, Snapshot: []byte("{}"),
			}); finishErr != nil {
				return nil, finishErr
			}
		} else if _, setErr := qtx.SetPlacementPhase(ctx, genDb.SetPlacementPhaseParams{
			Status: genDb.PlacementStatusCanceled, DeploymentID: deploymentID,
			ClusterID: placement.ClusterID, FromStatuses: placementStatusNames(unstartedStatuses...),
		}); setErr != nil {
			return nil, setErr
		}
		if placement.Status != genDb.PlacementStatusPending {
			if revertErr := revertPlacement(ctx, qtx, render, deployment, placement); revertErr != nil {
				return nil, revertErr
			}
		}
		reverted = append(reverted, placement.Region)
	}
	if len(reverted) == 0 {
		return nil, errDeploymentFinished
	}
	canceledBy := uuid.Must(uuid.NewV7())
	if setErr := qtx.SetDeploymentCanceledBy(ctx, genDb.SetDeploymentCanceledByParams{
		ID: deploymentID, CanceledByAuditID: canceledBy,
	}); setErr != nil {
		return nil, fmt.Errorf("record who canceled deployment: %w", setErr)
	}
	if cancelErr := cancelUnusedBuild(ctx, qtx, deployment, canceledBy); cancelErr != nil {
		return nil, cancelErr
	}
	if _, recomputeErr := finishDeploymentTransition(ctx, qtx, deployment); recomputeErr != nil {
		return nil, fmt.Errorf("recompute canceled deployment: %w", recomputeErr)
	}
	rollbacks := []uuid.UUID{}
	if rollback != nil {
		rollbacks, err = rollbackFinishedRegions(ctx, qtx, render, rollback, deployment, finished)
		if err != nil {
			return nil, err
		}
	}
	if bumpErr := bumpEnvironmentRevision(ctx, qtx, deployment.EnvironmentID); bumpErr != nil {
		return nil, bumpErr
	}
	data := map[string]any{
		events.FieldDeploymentID: deploymentID.String(),
		events.FieldReverted:     reverted,
		events.FieldKept:         kept,
		events.FieldRollbacks:    rollbacks,
	}
	if err = events.Observe(ctx, qtx, events.Observation{
		Type:          events.DeploymentCanceled,
		WorkspaceID:   new(resource.WorkspaceID),
		ResourceID:    new(resource.ID),
		EnvironmentID: new(deployment.EnvironmentID),
		SubjectType:   events.SubjectDeployment,
		SubjectID:     new(deploymentID),
		Data:          data,
	}); err != nil {
		return nil, err
	}
	if err = audit.Record(ctx, qtx, audit.Action{
		ID:            canceledBy,
		Name:          audit.DeploymentCancelRequested,
		WorkspaceID:   new(resource.WorkspaceID),
		ResourceID:    new(resource.ID),
		EnvironmentID: new(deployment.EnvironmentID),
		Target:        audit.Target{Type: events.SubjectDeployment, ID: new(deploymentID)},
		Data:          data,
	}); err != nil {
		return nil, err
	}
	return rollbacks, nil
}

// rollbackFinishedRegions deploys, to each finished region with an earlier deployment that ran
// there, that deployment's spec: one rollback deployment per earlier deployment.
func rollbackFinishedRegions(
	ctx context.Context,
	qtx *genDb.Queries,
	render placementRenderer,
	counts *limits.Effective,
	canceled genDb.Deployment,
	finished []genDb.DeploymentRegion,
) ([]uuid.UUID, error) {
	var previousIDs []uuid.UUID
	previous := map[uuid.UUID]genDb.Deployment{}
	targets := map[uuid.UUID][]placementTarget{}
	for _, placement := range finished {
		prev, err := qtx.PreviousLiveDeploymentForCluster(ctx, genDb.PreviousLiveDeploymentForClusterParams{
			DeploymentID: canceled.ID, ClusterID: placement.ClusterID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("find previous deployment in %s: %w", placement.Region, err)
		}
		if _, seen := previous[prev.ID]; !seen {
			previousIDs = append(previousIDs, prev.ID)
			previous[prev.ID] = prev
		}
		targets[prev.ID] = append(
			targets[prev.ID],
			placementTarget{region: placement.Region, clusterID: placement.ClusterID},
		)
	}
	rollbacks := []uuid.UUID{}
	for _, id := range previousIDs {
		restored, err := rollbackRegions(ctx, qtx, render, counts, canceled, previous[id], targets[id])
		if err != nil {
			return nil, err
		}
		rollbacks = append(rollbacks, restored)
	}
	return rollbacks, nil
}

// rollbackRegions creates a rollback deployment of previous to the regions the canceled
// deployment already runs.
func rollbackRegions(
	ctx context.Context,
	qtx *genDb.Queries,
	render placementRenderer,
	counts *limits.Effective,
	canceled, previous genDb.Deployment,
	targets []placementTarget,
) (uuid.UUID, error) {
	spec, err := converter.StoredDeploymentSpec(previous, render.resource.Type)
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: decode deployment %s: %w", errDesiredSpec, previous.ID, err)
	}
	if lockErr := lockPinnedBuildImage(ctx, qtx, deploymentBuild(spec)); lockErr != nil {
		return uuid.Nil, lockErr
	}
	service, job := spec.GetService(), spec.GetJob()
	regions := make(map[string]*deploymentv1.RegionDeploymentTarget, len(targets))
	for _, target := range targets {
		regions[target.region] = service.GetRegions()[target.region]
		if job != nil {
			regions[target.region] = job.GetRegions()[target.region]
		}
	}
	if job != nil {
		job.Regions = regions
		config, configErr := resourceEnvironment(ctx, qtx, canceled.ResourceID, canceled.EnvironmentID)
		if configErr != nil {
			return uuid.Nil, configErr
		}
		if settingsErr := recordJobVersionSettings(ctx, qtx, config, job); settingsErr != nil {
			return uuid.Nil, settingsErr
		}
	} else {
		service.Regions = regions
	}
	requested := uuid.Must(uuid.NewV7())
	restored, err := createDeployment(ctx, qtx, counts, newDeployment{
		params: genDb.CreateDeploymentParams{
			ResourceID:         canceled.ResourceID,
			EnvironmentID:      canceled.EnvironmentID,
			RequestedByAuditID: requested,
			CommitSha:          previous.CommitSha,
			CommitDirty:        previous.CommitDirty,
			Trigger:            genDb.DeploymentTriggerRollback,
			SourceDeploymentID: &previous.ID,
		},
		service:  service,
		job:      job,
		resolved: storedResolution(previous),
		targets:  targets,
		render:   render.payload,
		restores: true,
	})
	if err != nil {
		return uuid.Nil, err
	}
	regionNames := targetRegions(targets)
	if err = recordDeploymentCreated(
		ctx,
		qtx,
		requested,
		render.resource,
		canceled.EnvironmentID,
		restored,
		regionNames,
		genDb.DeploymentTriggerRollback,
	); err != nil {
		return uuid.Nil, err
	}
	if err = writeDeploymentActivity(ctx, qtx, canceled.ID, activityScope{}, []activityEntry{{
		Message:  "Rolled back " + strings.Join(regionNames, ", ") + " to " + shortDeploymentID(previous.ID),
		Severity: activityWarn,
	}}); err != nil {
		return uuid.Nil, err
	}
	if err = writeDeploymentActivity(ctx, qtx, restored, activityScope{}, []activityEntry{{
		Message:  "Rollback of " + shortDeploymentID(canceled.ID) + " after it was canceled",
		Severity: activityInfo,
	}}); err != nil {
		return uuid.Nil, err
	}
	return restored, nil
}

// revertPlacement points the region back at the deployment that ran there before, or removes
// the Application when none did.
func revertPlacement(
	ctx context.Context,
	qtx *genDb.Queries,
	render placementRenderer,
	canceled genDb.Deployment,
	placement genDb.DeploymentRegion,
) error {
	live, err := qtx.GetResourceEnvironmentPlacement(ctx, genDb.GetResourceEnvironmentPlacementParams{
		ResourceID: canceled.ResourceID, EnvironmentID: canceled.EnvironmentID, ClusterID: placement.ClusterID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get placement in %s: %w", placement.Region, err)
	}
	if live.DeploymentID == nil || *live.DeploymentID != canceled.ID {
		return nil
	}
	previous, err := qtx.PreviousRunningDeploymentForCluster(ctx, genDb.PreviousRunningDeploymentForClusterParams{
		DeploymentID: canceled.ID, ClusterID: placement.ClusterID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		if movedErr := checkMovedToVolume(ctx, qtx, canceled, render.resource.Type); movedErr != nil {
			return movedErr
		}
		return removePlacement(ctx, qtx, canceled.ResourceID, canceled.EnvironmentID, placement.ClusterID)
	}
	if err != nil {
		return fmt.Errorf("find previous deployment in %s: %w", placement.Region, err)
	}
	spec, err := converter.StoredDeploymentSpec(previous, render.resource.Type)
	if err != nil {
		return fmt.Errorf("%w: decode deployment %s: %w", errDesiredSpec, previous.ID, err)
	}
	target := placementTarget{region: placement.Region, clusterID: placement.ClusterID}
	if volumeErr := checkVolumeVersion(
		ctx, qtx, canceled.ResourceID, canceled.EnvironmentID, spec, []placementTarget{target},
	); volumeErr != nil {
		return volumeErr
	}
	if placeErr := placeDeployment(ctx, qtx, render, previous, target, spec); placeErr != nil {
		return fmt.Errorf("%w: %w", errDesiredSpec, placeErr)
	}
	return nil
}

// checkMovedToVolume refuses to remove a deployment that moved its resource to a volume's cluster: the
// version that ran before, on another cluster, has no volume.
func checkMovedToVolume(
	ctx context.Context, qtx *genDb.Queries, canceled genDb.Deployment, resourceType genDb.ResourceType,
) error {
	spec, err := converter.StoredDeploymentSpec(canceled, resourceType)
	if err != nil {
		return fmt.Errorf("%w: decode deployment %s: %w", errDesiredSpec, canceled.ID, err)
	}
	if deploymentVolume(spec) == nil {
		return nil
	}
	running, err := qtx.ListRunningPlacements(ctx, genDb.ListRunningPlacementsParams{
		EnvironmentID: canceled.EnvironmentID, ResourceIds: []uuid.UUID{canceled.ResourceID},
	})
	if err != nil {
		return fmt.Errorf("list running placements: %w", err)
	}
	if len(running) > 0 {
		return errVolumeVersion
	}
	return nil
}

// cancelUnusedBuild cancels the deployment's unfinished build for the audit record canceledBy,
// unless another deployment in flight waits for or runs it.
func cancelUnusedBuild(
	ctx context.Context,
	qtx *genDb.Queries,
	deployment genDb.Deployment,
	canceledBy uuid.UUID,
) error {
	if deployment.BuildID == nil {
		return nil
	}
	used, err := qtx.BuildUsedByOtherDeployments(ctx, genDb.BuildUsedByOtherDeploymentsParams{
		BuildID: *deployment.BuildID, DeploymentID: deployment.ID,
	})
	if err != nil {
		return fmt.Errorf("check build use: %w", err)
	}
	if used {
		return nil
	}
	_, err = cancelBuildTx(ctx, qtx, *deployment.BuildID, deployment.ResourceID, canceledBy, "canceled")
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}

func shortDeploymentID(id uuid.UUID) string {
	return id.String()[28:]
}

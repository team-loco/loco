package service

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// placementLiveStatuses are the placement statuses a region can still serve or roll out in.
var placementLiveStatuses = []genDb.PlacementStatus{
	genDb.PlacementStatusPending,
	genDb.PlacementStatusDeploying,
	genDb.PlacementStatusRunning,
	genDb.PlacementStatusDegraded,
	genDb.PlacementStatusCrashed,
}

// nextPlacementStatus is where a report of the placement's current revision moves it. A stopped
// revision fails when the previous revision serves in its place, its startup failed, or it missed its deploy timeout,
// and crashes otherwise. A deployed revision whose replica used up its restarts keeps running and
// crashes until the replica recovers; one whose replica restarted or stopped being ready is
// degraded until the controller reports it healthy again.
func nextPlacementStatus(previous genDb.PlacementStatus, report *agentv1.PlacementStatus) genDb.PlacementStatus {
	ran := previous == genDb.PlacementStatusRunning || previous == genDb.PlacementStatusDegraded
	switch {
	case report.GetStopped().GetRollout(),
		report.GetStopped().GetReason() == agentv1.StopReason_STOP_REASON_DEPLOY_TIMEOUT,
		report.GetStopped().GetReason() == agentv1.StopReason_STOP_REASON_STARTUP_FAILED:
		return genDb.PlacementStatusFailed
	case report.GetStopped() != nil,
		report.GetProblem().GetReason() == string(loco.ProblemRestartsExhausted):
		return genDb.PlacementStatusCrashed
	case report.GetHealthy():
		return genDb.PlacementStatusRunning
	case ran:
		return genDb.PlacementStatusDegraded
	default:
		return previous
	}
}

func placementStatusNames(statuses ...genDb.PlacementStatus) []string {
	names := make([]string, 0, len(statuses))
	for _, status := range statuses {
		names = append(names, string(status))
	}
	return names
}

// A transition compares two read projections under the resource lock. Only timestamps and
// events are written; neither the aggregate status nor readiness is cached.
type deploymentStatusChange struct {
	PreviousStatus  genDb.DeploymentStatus
	Status          genDb.DeploymentStatus
	PreviouslyReady bool
	Ready           bool
}

func terminalDeployment(status genDb.DeploymentStatus) bool {
	switch status {
	case genDb.DeploymentStatusFailed, genDb.DeploymentStatusCanceled, genDb.DeploymentStatusSuperseded:
		return true
	default:
		return false
	}
}

func finishDeploymentTransition(
	ctx context.Context,
	qtx *genDb.Queries,
	before genDb.Deployment,
) (deploymentStatusChange, error) {
	after, err := qtx.GetDeploymentByID(ctx, before.ID)
	if err != nil {
		return deploymentStatusChange{}, fmt.Errorf("read deployment transition: %w", err)
	}
	change := deploymentStatusChange{
		PreviousStatus:  before.Status,
		Status:          after.Status,
		PreviouslyReady: before.Ready,
		Ready:           after.Ready,
	}
	if err := qtx.RecordDeploymentTimes(ctx, genDb.RecordDeploymentTimesParams{
		ID:       before.ID,
		Ready:    after.Ready,
		Terminal: terminalDeployment(after.Status),
		Changed:  after.Status != before.Status,
	}); err != nil {
		return change, fmt.Errorf("record deployment times: %w", err)
	}
	if change.Ready && !change.PreviouslyReady {
		if err := recordDeploymentEvent(
			ctx,
			qtx,
			before.ID,
			events.DeploymentReady,
			change,
			transitionCause{},
		); err != nil {
			return change, err
		}
	}
	return change, nil
}

// liveDeployment is the deployment one region of a resource's environment runs or is about to
// run, with that region's placement.
type liveDeployment struct {
	genDb.Deployment
	ClusterID       uuid.UUID
	Region          string
	Replicas        int32
	PlacementStatus genDb.PlacementStatus
}

func liveDeployments(rows []genDb.ListLiveDeploymentsForResourceRow) []liveDeployment {
	live := make([]liveDeployment, 0, len(rows))
	for _, row := range rows {
		live = append(live, liveDeployment{
			Deployment:      row.Deployment,
			ClusterID:       row.ClusterID,
			Region:          row.Region,
			Replicas:        row.DesiredReplicas,
			PlacementStatus: row.PlacementStatus,
		})
	}
	return live
}

func listLiveDeploymentsForResource(
	ctx context.Context,
	q genDb.Querier,
	resourceID uuid.UUID,
) ([]liveDeployment, error) {
	rows, err := q.ListLiveDeploymentsForResource(ctx, resourceID)
	if err != nil {
		return nil, fmt.Errorf("list live deployments: %w", err)
	}
	return liveDeployments(rows), nil
}

func listLiveDeploymentsForEnvironment(
	ctx context.Context,
	q genDb.Querier,
	resourceID, environmentID uuid.UUID,
) ([]liveDeployment, error) {
	all, err := listLiveDeploymentsForResource(ctx, q, resourceID)
	if err != nil {
		return nil, err
	}
	var live []liveDeployment
	for _, deployment := range all {
		if deployment.EnvironmentID == environmentID {
			live = append(live, deployment)
		}
	}
	return live, nil
}

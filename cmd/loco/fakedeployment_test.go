package main

import (
	"context"
	"maps"
	"slices"
	"strings"

	"connectrpc.com/connect/v2"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/gen/go/loco/deployment/v1/deploymentv1connect"
)

const fakeFailedMessage = "replicas crash on start"
const fakeBuildFailure = "RUN go build exited with code 1"

type fakeDeploymentService struct {
	deploymentv1connect.UnimplementedDeploymentServiceHandler

	api *fakeAPI
}

func (s *fakeDeploymentService) WatchDeployment(
	ctx context.Context,
	req *deploymentv1.WatchDeploymentRequest,
	stream deploymentv1connect.DeploymentServiceWatchDeploymentServerStream,
) error {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: deploymentv1connect.DeploymentServiceWatchDeploymentProcedure},
		info.RequestHeader(),
	); err != nil {
		return err
	}
	f.mu.Lock()
	outcome, ok := f.platform.deploymentOutcomes[req.GetDeploymentId()]
	finalPlacements := f.platform.deploymentPlacements[req.GetDeploymentId()]
	canceledBy := f.platform.deploymentCanceledBy[req.GetDeploymentId()]
	building := false
	if len(f.platform.applies) > 0 {
		apply := f.platform.applies[len(f.platform.applies)-1]
		building = apply.GetBuilds()[strings.TrimPrefix(req.GetDeploymentId(), "dep-")] != ""
	}
	buildOutcome := f.platform.outcome
	f.mu.Unlock()
	if !ok {
		outcome = deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_RUNNING
	}
	placement := &deploymentv1.DeploymentPlacement{Region: fakeDefaultRegion}
	deployment := &deploymentv1.Deployment{
		Id:         req.GetDeploymentId(),
		Status:     outcome,
		Placements: []*deploymentv1.DeploymentPlacement{placement},
	}
	offset := int64(0)
	if building {
		offset = 4
		messages := []string{"Fetching source", "Building image", "Pushing image", "Build succeeded"}
		if buildOutcome == outcomeFailed {
			messages = []string{"Fetching source", "Building image", "Build failed"}
		}
		if buildOutcome == outcomeRunning {
			messages = messages[:1]
		}
		deployment.Status = deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_BUILDING
		placement.Status = deploymentv1.PlacementStatus_PLACEMENT_STATUS_PENDING
		activity := buildActivity(messages, req.GetAfterSeq())
		if buildOutcome == outcomeFailed {
			deployment.Status = deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_FAILED
			placement.Status = deploymentv1.PlacementStatus_PLACEMENT_STATUS_FAILED
			placement.Problem = &deploymentv1.Problem{
				Reason:  "build_failed",
				Message: "The build failed.",
				Detail:  fakeBuildFailure,
			}
		}
		if err := stream.Send(
			&deploymentv1.WatchDeploymentResponse{
				Deployment:      deployment,
				Activity:        activity,
				HasMoreActivity: buildOutcome == outcomeSucceeded,
			},
		); err != nil {
			return err
		}
		if buildOutcome == outcomeFailed || buildOutcome == outcomeRunning {
			<-ctx.Done()
			return ctx.Err()
		}
	}
	if kept := keptPlacement(finalPlacements); kept != nil {
		deployment.Status, deployment.Placements = outcome, finalPlacements
		return stream.Send(&deploymentv1.WatchDeploymentResponse{
			Deployment: deployment, Activity: []*deploymentv1.Activity{unchangedActivity(offset+1, kept)},
		})
	}
	if req.GetAfterSeq() < offset+1 {
		deployment.Status = deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_DEPLOYING
		placement.Status = deploymentv1.PlacementStatus_PLACEMENT_STATUS_DEPLOYING
		if err := stream.Send(
			&deploymentv1.WatchDeploymentResponse{
				Deployment:      deployment,
				HasMoreActivity: true,
				Activity: []*deploymentv1.Activity{
					{Seq: offset + 1, ReplicaName: req.GetDeploymentId(), Message: "Starting"},
				},
			},
		); err != nil {
			return err
		}
		if outcome == deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_DEPLOYING {
			return connect.NewError(connect.CodeUnavailable, "stream dropped")
		}
	}
	if outcome == deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_DEPLOYING {
		outcome = deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_RUNNING
	}
	deployment.Status = outcome
	if canceledBy != "" {
		deployment.CanceledBy = &auditv1.PrincipalSnapshot{Type: "user", Name: canceledBy}
	}
	placement.Status = deploymentv1.PlacementStatus(
		deploymentv1.PlacementStatus_value["PLACEMENT_STATUS_"+strings.TrimPrefix(outcome.String(), "DEPLOYMENT_STATUS_")],
	)
	settle(deployment, placement)
	if outcome == deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_CRASHED && req.GetAfterSeq() < offset+2 {
		if err := sendUnstarted(stream, deployment.GetId()); err != nil {
			return err
		}
	}
	if len(finalPlacements) > 0 {
		deployment.Placements = finalPlacements
		for _, final := range finalPlacements {
			if final.GetStatus() == deploymentv1.PlacementStatus_PLACEMENT_STATUS_FAILED {
				final.Problem = placement.GetProblem()
			}
		}
	}
	var activity []*deploymentv1.Activity
	if req.GetAfterSeq() < offset+2 {
		activity = []*deploymentv1.Activity{
			{Seq: offset + 2, ReplicaName: req.GetDeploymentId(), Message: "Serving traffic"},
		}
	}
	if req.GetAfterSeq() < offset+3 {
		activity = append(activity, &deploymentv1.Activity{Seq: offset + 3, Message: "Scaled to 3 replicas"})
	}
	err := stream.Send(&deploymentv1.WatchDeploymentResponse{Deployment: deployment, Activity: activity})
	if err != nil {
		return err
	}
	// The API ends a watch only on canceled and superseded deployments.
	if outcome == deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_CANCELED ||
		outcome == deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_SUPERSEDED {
		return nil
	}
	<-ctx.Done()
	return ctx.Err()
}

// buildActivity is the build's activity entries after afterSeq.
func buildActivity(messages []string, afterSeq int64) []*deploymentv1.Activity {
	var activity []*deploymentv1.Activity
	for i, message := range messages {
		if seq := int64(i + 1); seq > afterSeq {
			entry := &deploymentv1.Activity{Seq: seq, Message: message}
			if message == "Build failed" {
				entry.Detail = fakeBuildFailure
			}
			activity = append(activity, entry)
		}
	}
	return activity
}

// unchangedActivity is the entry the API writes for a region it left to the deployment already running there.
func unchangedActivity(seq int64, kept *deploymentv1.DeploymentPlacement) *deploymentv1.Activity {
	return &deploymentv1.Activity{
		Seq: seq, Region: kept.GetRegion(), Message: "Unchanged",
		Detail: "deployment " + kept.GetSupersededBy() +
			" already runs this image and configuration, so nothing rolled out",
	}
}

// keptPlacement is the superseded region the API left to the deployment that already ran its image, if any.
func keptPlacement(placements []*deploymentv1.DeploymentPlacement) *deploymentv1.DeploymentPlacement {
	for _, placement := range placements {
		if placement.GetStatus() == deploymentv1.PlacementStatus_PLACEMENT_STATUS_SUPERSEDED &&
			placement.GetSupersededBy() != "" {
			return placement
		}
	}
	return nil
}

// settle stamps a running deployment's start and a failed or crashed placement's problem. A
// superseded deployment carries no start, as one replaced in a region it never deployed in does.
func settle(deployment *deploymentv1.Deployment, placement *deploymentv1.DeploymentPlacement) {
	switch deployment.GetStatus() {
	case deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_RUNNING:
		deployment.StartedAt = timestamppb.Now()
	case deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_FAILED,
		deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_CRASHED:
		placement.Problem = &deploymentv1.Problem{
			Message: fakeFailedMessage, Facts: &deploymentv1.ProblemFacts{ExitCode: proto.Int32(1)},
		}
	}
}

// sendUnstarted sends the running a deployment shows before it starts, which a crash can follow.
func sendUnstarted(stream deploymentv1connect.DeploymentServiceWatchDeploymentServerStream, id string) error {
	return stream.Send(&deploymentv1.WatchDeploymentResponse{Deployment: &deploymentv1.Deployment{
		Id:     id,
		Status: deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_RUNNING,
		Placements: []*deploymentv1.DeploymentPlacement{
			{Region: fakeDefaultRegion, Status: deploymentv1.PlacementStatus_PLACEMENT_STATUS_RUNNING},
		},
	}})
}

func (s *fakeDeploymentService) ListDeployments(
	ctx context.Context,
	req *deploymentv1.ListDeploymentsRequest,
) (*deploymentv1.ListDeploymentsResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: deploymentv1connect.DeploymentServiceListDeploymentsProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.platform.listedDeployments) > 0 {
		return listDeployments(f.platform.listedDeployments, req)
	}
	response := &deploymentv1.ListDeploymentsResponse{}
	for _, id := range slices.Sorted(maps.Keys(f.platform.deploymentOutcomes)) {
		deployment := &deploymentv1.Deployment{Id: id, Status: f.platform.deploymentOutcomes[id]}
		settle(deployment, &deploymentv1.DeploymentPlacement{})
		response.Deployments = append(response.Deployments, deployment)
	}
	return response, nil
}

func (s *fakeDeploymentService) CancelDeployment(
	ctx context.Context,
	req *deploymentv1.CancelDeploymentRequest,
) (*deploymentv1.CancelDeploymentResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: deploymentv1connect.DeploymentServiceCancelDeploymentProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.platform.cancelRefused {
		return nil, connect.NewError(connect.CodeFailedPrecondition,
			"the deployment finished or already runs in every region; roll back or redeploy instead")
	}
	f.platform.canceledDeployments = append(f.platform.canceledDeployments, req.GetDeploymentId())
	return &deploymentv1.CancelDeploymentResponse{}, nil
}

// fakeCreatedDeploymentID is the ID CreateDeployment returns.
const fakeCreatedDeploymentID = "dep-new"

func (s *fakeDeploymentService) CreateDeployment(
	ctx context.Context,
	req *deploymentv1.CreateDeploymentRequest,
) (*deploymentv1.CreateDeploymentResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	f := s.api
	if _, _, err := f.authenticate(
		connect.Spec{Procedure: deploymentv1connect.DeploymentServiceCreateDeploymentProcedure},
		info.RequestHeader(),
	); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.platform.createdDeployments = append(f.platform.createdDeployments, proto.CloneOf(req))
	return &deploymentv1.CreateDeploymentResponse{DeploymentId: fakeCreatedDeploymentID}, nil
}

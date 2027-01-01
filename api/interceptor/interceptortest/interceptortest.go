// Package interceptortest provides RPC handlers for testing the API's interceptors.
package interceptortest

import (
	"context"

	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/gen/go/loco/deployment/v1/deploymentv1connect"
)

// HeldWatches sends one message on each deployment watch and holds it open until the client leaves.
type HeldWatches struct {
	deploymentv1connect.UnimplementedDeploymentServiceHandler
}

func (HeldWatches) GetDeployment(
	context.Context, *deploymentv1.GetDeploymentRequest,
) (*deploymentv1.GetDeploymentResponse, error) {
	return &deploymentv1.GetDeploymentResponse{}, nil
}

func (HeldWatches) WatchDeployment(
	ctx context.Context,
	_ *deploymentv1.WatchDeploymentRequest,
	stream deploymentv1connect.DeploymentServiceWatchDeploymentServerStream,
) error {
	if err := stream.Send(&deploymentv1.WatchDeploymentResponse{}); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

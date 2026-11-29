package service

import (
	"testing"

	"connectrpc.com/connect/v2"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

func TestDeploymentCreationRequiresAPrincipal(t *testing.T) {
	t.Parallel()
	_, err := (&DeploymentServer{}).CreateDeployment(t.Context(), &deploymentv1.CreateDeploymentRequest{})
	wantCode(t, err, connect.CodeUnauthenticated)
}

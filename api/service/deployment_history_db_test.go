package service

import (
	"testing"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestDeploymentHistoryKeepsDiagnosticsAfterItsPlacementIsReplaced(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	first, err := createTestDeployment(t, f, sameRegionSpec)
	if err != nil {
		t.Fatal(err)
	}
	p := f.placement(t, f.clusterID)
	replica := &deploymentv1.Replica{
		Uid: "failed-pod", Name: "failed-replica", DeploymentId: first.GetDeploymentId(),
		PlacementRevision: p.DesiredRevision, State: "Stopped", Detail: "exit code 23",
	}
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, &agentv1.PlacementStatus{
		PlacementId:      p.ID.String(),
		DeploymentId:     first.GetDeploymentId(),
		ObservedRevision: p.DesiredRevision, DesiredReplicas: 1, Stopped: deployTimedOut(),
		Replicas: []*deploymentv1.Replica{replica},
		Problem: &agentv1.ProblemReport{
			Reason: "deploy_timeout", Detail: "startup probe failed", ReplicaName: replica.GetName(),
		},
	})
	before := f.getDeployment(t, first.GetDeploymentId()).GetPlacements()[0]
	if before.GetProblem().GetDetail() != "startup probe failed" ||
		before.GetProblem().GetLogsQuery() != "@replica:failed-replica" {
		t.Fatalf("failure diagnostics = %v", before)
	}
	if len(before.GetReplicas()) != 1 || !proto.Equal(before.GetReplicas()[0], replica) {
		t.Fatalf("reported replica = %v, want %v", before.GetReplicas(), replica)
	}
	if _, err = deployService(t, f, imageService()); err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	after := f.getDeployment(t, first.GetDeploymentId()).GetPlacements()[0]
	if after.GetLive() {
		t.Fatal("replaced deployment is still live")
	}
	if after.GetStatus() != before.GetStatus() {
		t.Fatalf("historical status = %s, want %s", after.GetStatus(), before.GetStatus())
	}
	if !proto.Equal(after.GetProblem(), before.GetProblem()) {
		t.Fatalf("historical problem = %v, want %v", after.GetProblem(), before.GetProblem())
	}
	if len(after.GetReplicas()) != 1 || !proto.Equal(after.GetReplicas()[0], replica) {
		t.Fatalf("historical replicas = %v, want %v", after.GetReplicas(), replica)
	}
	t.Logf("synthetic failed report -> replacement report -> GetDeployment history: %s", protojson.Format(after))
}

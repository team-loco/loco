package service

import (
	"testing"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
)

func TestHistoryUsesTheLastReportAfterCancelReactivatesADeployment(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	first, err := createTestDeployment(t, f, sameRegionSpec)
	if err != nil {
		t.Fatal(err)
	}
	report := func(uid string) {
		t.Helper()
		p := f.placement(t, f.clusterID)
		f.agentServer().recordStatus(t.Context(), f.clusterID, 0, &agentv1.PlacementStatus{
			PlacementId: p.ID.String(), DeploymentId: p.DeploymentID.String(), ObservedRevision: p.DesiredRevision,
			Healthy: true, Available: true, Deployed: true, ReadyReplicas: 1, DesiredReplicas: 1,
			Replicas: []*deploymentv1.Replica{{Uid: uid, Name: uid, DeploymentId: p.DeploymentID.String(),
				PlacementRevision: p.DesiredRevision, Ready: true, State: "Serving"}},
		})
	}
	report("original-pod")
	second, err := deployService(t, f, imageService())
	if err != nil {
		t.Fatal(err)
	}
	archived := f.getDeployment(t, first.GetDeploymentId()).GetPlacements()[0]
	if archived.GetLive() {
		t.Fatal("replaced deployment is still live")
	}
	if len(archived.GetReplicas()) != 1 || archived.GetReplicas()[0].GetUid() != "original-pod" {
		t.Fatalf("first historical snapshot = %v", archived)
	}
	if err := f.cancelDeployment(t, second.GetDeploymentId()); err != nil {
		t.Fatal(err)
	}
	report("replacement-pod")
	if _, err := deployService(t, f, imageService()); err != nil {
		t.Fatal(err)
	}
	report("next-deployment-pod")
	archived = f.getDeployment(t, first.GetDeploymentId()).GetPlacements()[0]
	if archived.GetLive() {
		t.Fatal("reactivated deployment is still live after its replacement")
	}
	if len(archived.GetReplicas()) != 1 || archived.GetReplicas()[0].GetUid() != "replacement-pod" {
		t.Fatalf("second historical snapshot = %v", archived)
	}
	t.Logf(
		"first archive: original-pod; after cancel reactivation and final replacement: %s",
		archived.GetReplicas()[0].GetUid(),
	)
}

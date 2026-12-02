package service

import (
	"testing"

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
		status := currentDeploymentReport(t, f)
		status.Healthy, status.Available, status.Deployed, status.ReadyReplicas = true, true, true, 1
		status.Replicas = []*deploymentv1.Replica{{Uid: uid, Name: uid, DeploymentId: status.GetDeploymentId(),
			PlacementRevision: status.GetObservedRevision(), Ready: true, State: "Serving"}}
		f.agentServer().recordStatus(t.Context(), f.clusterID, 0, status)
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
	canceled := f.getDeployment(t, second.GetDeploymentId())
	if canceled.GetStatus() != deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_CANCELED {
		t.Fatalf("canceled deployment = %v", canceled)
	}
	reactivated := f.getDeployment(t, first.GetDeploymentId()).GetPlacements()[0]
	if !reactivated.GetLive() {
		t.Fatal("earlier deployment is not live after cancel")
	}
	if len(reactivated.GetReplicas()) != 1 || reactivated.GetReplicas()[0].GetUid() != "original-pod" {
		t.Fatalf("reactivated deployment lost its original replica: %v", reactivated)
	}
	report("reactivated-pod")
	if _, err := deployService(t, f, imageService()); err != nil {
		t.Fatal(err)
	}
	report("next-deployment-pod")
	archived = f.getDeployment(t, first.GetDeploymentId()).GetPlacements()[0]
	if archived.GetLive() {
		t.Fatal("reactivated deployment is still live after its replacement")
	}
	if len(archived.GetReplicas()) != 1 || archived.GetReplicas()[0].GetUid() != "reactivated-pod" {
		t.Fatalf("next-deployment-pod overwrote reactivated history: %v", archived)
	}
}

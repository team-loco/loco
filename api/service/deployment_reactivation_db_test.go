package service

import (
	"testing"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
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
			PlacementRevision: status.GetObservedRevision(), Ready: true, State: string(loco.ReplicaServing)}}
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
	var finishedReplica string
	if err := f.pool.QueryRow(t.Context(), `SELECT snapshot->'replicas'->0->>'uid'
 FROM deployment_region_results WHERE deployment_id=$1 AND region=$2
`, first.GetDeploymentId(), testRegion).Scan(&finishedReplica); err != nil {
		t.Fatal(err)
	}
	if finishedReplica != "reactivated-pod" {
		t.Fatalf("reactivated region did not record its new finish: %s", finishedReplica)
	}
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

func TestCancelThenReplaceKeepsTheLastAttributableSnapshot(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	first, err := createTestDeployment(t, f, sameRegionSpec)
	if err != nil {
		t.Fatal(err)
	}
	report := func(id, name string, healthy bool) {
		t.Helper()
		p := f.placement(t, f.clusterID)
		f.agentServer().recordStatus(t.Context(), f.clusterID, 0, &agentv1.PlacementStatus{
			PlacementId:      p.ID.String(),
			DeploymentId:     id,
			ObservedRevision: p.DesiredRevision,
			Healthy:          healthy,
			Available:        healthy,
			Deployed:         healthy,
			DesiredReplicas:  1,
			Replicas: []*deploymentv1.Replica{
				{
					Uid:               name,
					Name:              name,
					DeploymentId:      id,
					PlacementRevision: p.DesiredRevision,
					State:             string(loco.ReplicaStarting),
				},
			},
		})
	}
	report(first.GetDeploymentId(), "original-replica", true)
	second, err := deployService(t, f, imageService())
	if err != nil {
		t.Fatal(err)
	}
	report(second.GetDeploymentId(), "unfinished-replica", false)
	if err := f.cancelDeployment(t, second.GetDeploymentId()); err != nil {
		t.Fatal(err)
	}
	if _, err := deployService(t, f, imageService()); err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	replicas := f.getDeployment(t, first.GetDeploymentId()).GetPlacements()[0].GetReplicas()
	if len(replicas) != 1 || replicas[0].GetUid() != "original-replica" {
		t.Fatalf("lost last attributable snapshot: %v", replicas)
	}
}

func TestTheServingVersionsLastReportSurvivesTheNextVersionsReports(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	first, err := createTestDeployment(t, f, sameRegionSpec)
	if err != nil {
		t.Fatal(err)
	}
	original := f.placement(t, f.clusterID)
	report := func(id, name string, revision int64, healthy bool) {
		t.Helper()
		f.agentServer().recordStatus(t.Context(), f.clusterID, 0, &agentv1.PlacementStatus{
			PlacementId:      original.ID.String(),
			DeploymentId:     id,
			ObservedRevision: revision,
			Healthy:          healthy,
			Available:        healthy,
			Deployed:         healthy,
			DesiredReplicas:  1,
			Replicas: []*deploymentv1.Replica{
				{
					Uid:               name,
					Name:              name,
					DeploymentId:      id,
					PlacementRevision: revision,
					State:             string(loco.ReplicaServing),
				},
			},
		})
	}
	report(first.GetDeploymentId(), "original-observation", original.DesiredRevision, true)
	second, err := deployService(t, f, imageService())
	if err != nil {
		t.Fatal(err)
	}
	report(first.GetDeploymentId(), "last-serving-observation", original.DesiredRevision, true)
	assertLast := func() {
		t.Helper()
		replicas := f.getDeployment(t, first.GetDeploymentId()).GetPlacements()[0].GetReplicas()
		if len(replicas) != 1 || replicas[0].GetUid() != "last-serving-observation" {
			t.Fatalf("serving version's last report = %v", replicas)
		}
	}
	assertLast()
	current := f.placement(t, f.clusterID)
	report(second.GetDeploymentId(), "next-observation", current.DesiredRevision, false)
	assertLast()
	report(second.GetDeploymentId(), "next-observation", current.DesiredRevision, true)
	assertLast()
}

func TestALateCanceledReportKeepsItsSnapshotWhenTheNextReportArrives(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := createTestDeployment(t, f, sameRegionSpec); err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	second, err := deployService(t, f, imageService())
	if err != nil {
		t.Fatal(err)
	}
	late := currentDeploymentReport(t, f)
	late.Replicas = []*deploymentv1.Replica{
		{
			Uid:               "before-cancel",
			DeploymentId:      second.GetDeploymentId(),
			PlacementRevision: late.GetObservedRevision(),
			State:             string(loco.ReplicaStarting),
		},
	}
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, late)
	if err = f.cancelDeployment(t, second.GetDeploymentId()); err != nil {
		t.Fatal(err)
	}
	late.Replicas[0].Uid = "late-canceled-pod"
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, late)
	assertCanceled := func() {
		t.Helper()
		got := f.getDeployment(t, second.GetDeploymentId())
		if got.GetStatus() != deploymentv1.DeploymentStatus_DEPLOYMENT_STATUS_CANCELED {
			t.Fatalf("late report changed cancel outcome: %v", got)
		}
		replicas := got.GetPlacements()[0].GetReplicas()
		if len(replicas) != 1 || replicas[0].GetUid() != "late-canceled-pod" {
			t.Fatalf("canceled snapshot = %v", replicas)
		}
	}
	assertCanceled()
	f.finishRollouts(t)
	assertCanceled()
}

package service

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

func TestServingDeploymentFollowsAcceptedObservation(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	deploy := func() uuid.UUID {
		t.Helper()
		id, err := f.deploy(ctx, staticSpec)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	first := deploy()
	firstPlacement := f.placement(t, f.clusterID)
	server := f.agentServer()
	report := &agentv1.PlacementStatus{
		PlacementId:      firstPlacement.ID.String(),
		DeploymentId:     first.String(),
		ObservedRevision: firstPlacement.DesiredRevision,
		Available:        true,
		Healthy:          true,
		Deployed:         true,
		ReadyReplicas:    1,
		Replicas: []*deploymentv1.Replica{
			{
				Uid:               "pod-first",
				DeploymentId:      first.String(),
				Ready:             true,
				State:             string(loco.ReplicaServing),
				PlacementRevision: firstPlacement.DesiredRevision,
			},
		},
	}
	server.recordStatus(ctx, f.clusterID, 0, report)
	second := deploy()
	secondRevision := f.placement(t, f.clusterID).DesiredRevision
	assertServingDeployments(t, f, second, first)
	third := deploy()
	thirdPlacement := f.placement(t, f.clusterID)

	// Revision two arrives after three is desired. Preserve its own attribution,
	// but do not advance the old deployment's lifecycle.
	secondStatus := f.deploymentStatus(t, second)
	report.DeploymentId = second.String()
	report.ObservedRevision = secondRevision
	report.ReadyReplicas = 2
	report.Replicas = append(report.Replicas, &deploymentv1.Replica{
		Uid:               "pod-second",
		DeploymentId:      second.String(),
		Ready:             true,
		State:             string(loco.ReplicaFailing),
		PlacementRevision: secondRevision,
	})
	server.recordStatus(ctx, f.clusterID, 0, report)
	assertServingDeployments(t, f, third, first, second)
	if got := f.deploymentStatus(t, second); got != secondStatus {
		t.Fatalf("old lifecycle advanced: %s", got)
	}
	server.recordStatus(ctx, f.clusterID, 0, &agentv1.PlacementStatus{
		PlacementId: firstPlacement.ID.String(), DeploymentId: first.String(), ObservedRevision: secondRevision,
	})
	if got := f.placement(t, f.clusterID).ReadyReplicas; got != 2 {
		t.Fatalf("conflicting deployment context replaced the accepted observation: %d", got)
	}
	assertServingDeployments(t, f, third, first, second)
	report.DeploymentId = first.String()
	report.ObservedRevision = firstPlacement.DesiredRevision
	report.Replicas = nil
	server.recordStatus(ctx, f.clusterID, 0, report)
	assertServingDeployments(t, f, third, first, second)

	report.DeploymentId = third.String()
	report.ObservedRevision = thirdPlacement.DesiredRevision
	report.Available = false
	report.Healthy = false
	report.ReadyReplicas = 1
	report.Stopped = deployTimedOut()
	report.Problem = &agentv1.ProblemReport{Reason: "restarting"}
	report.Replicas = []*deploymentv1.Replica{
		{
			Uid:               "pod-second",
			DeploymentId:      second.String(),
			Ready:             true,
			State:             string(loco.ReplicaServing),
			PlacementRevision: secondRevision,
		},
		{
			Uid:               "pod-third",
			DeploymentId:      third.String(),
			State:             string(loco.ReplicaFailing),
			PlacementRevision: thirdPlacement.DesiredRevision,
		},
	}
	if _, err := f.pool.Exec(ctx, `CREATE FUNCTION reject_observation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'observation write failed'; END $$;
CREATE TRIGGER reject_observation BEFORE UPDATE ON deployment_rollouts
FOR EACH ROW EXECUTE FUNCTION reject_observation();`); err != nil {
		t.Fatal(err)
	}
	server.recordStatus(ctx, f.clusterID, 0, report)
	if got := f.placement(t, f.clusterID).ObservedRevision; got != secondRevision {
		t.Fatalf("snapshot failure advanced observation: %d", got)
	}
	assertServingDeployments(t, f, third, first, second)
	if _, err := f.pool.Exec(ctx, `DROP TRIGGER reject_observation ON deployment_rollouts`); err != nil {
		t.Fatal(err)
	}
	server.recordStatus(ctx, f.clusterID, 0, report)
	assertServingDeployments(t, f, third, second)
	if got := f.deploymentStatus(t, third); got != genDb.DeploymentStatusFailed {
		t.Fatalf("desired failure lost: %s", got)
	}

	report.Replicas = nil
	report.ReadyReplicas = 0
	server.recordStatus(ctx, f.clusterID, 0, report)
	assertServingDeployments(t, f, third)

	// A replacement placement starts at revision one and must not inherit any
	// prior placement's ready Pods, even for the same resource and environment.
	if _, err := f.pool.Exec(ctx, `DELETE FROM placements WHERE id=$1`, thirdPlacement.ID); err != nil {
		t.Fatal(err)
	}
	fourth := deploy()
	replacement := f.placement(t, f.clusterID)
	if replacement.ID == thirdPlacement.ID {
		t.Fatal("placement identity reused")
	}
	assertServingDeployments(t, f, fourth)
	report.Replicas = []*deploymentv1.Replica{
		{Uid: "old-pod", DeploymentId: second.String(), Ready: true, State: string(loco.ReplicaServing)},
	}
	server.recordStatus(ctx, f.clusterID, 0, report)
	assertServingDeployments(t, f, fourth)
}

func assertServingDeployments(t *testing.T, f *deployFixture, desired uuid.UUID, want ...uuid.UUID) {
	t.Helper()
	row, err := f.queries.GetDeploymentView(t.Context(), desired)
	if err != nil {
		t.Fatal(err)
	}
	deployment, err := deploymentToProto(row)
	if err != nil {
		t.Fatal(err)
	}
	var got []uuid.UUID
	for _, replica := range deployment.GetPlacements()[0].GetReplicas() {
		if replica.GetReady() && replica.GetDeploymentId() != "" {
			got = append(got, uuid.MustParse(replica.GetDeploymentId()))
		}
	}
	slices.SortFunc(got, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	slices.SortFunc(want, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	got = slices.Compact(got)
	if !slices.Equal(got, want) {
		t.Fatalf("desired %s serving %v, want %v", desired, got, want)
	}
}

func TestServingObservationRetainsHistoryAndImage(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	deployments := make([]uuid.UUID, 3)
	digests := []string{"sha256:" + strings.Repeat("a", 64), "sha256:" + strings.Repeat("b", 64)}
	server := f.agentServer()
	var firstRevision int64
	var report *agentv1.PlacementStatus
	for i := range deployments {
		id, err := f.deploy(ctx, staticSpec)
		if err != nil {
			t.Fatal(err)
		}
		deployments[i] = id
		if i == 2 {
			break
		}
		insertObservedBuild(t, f, id, digests[i])
		p := f.placement(t, f.clusterID)
		if i == 0 {
			firstRevision = p.DesiredRevision
		}
		report = &agentv1.PlacementStatus{
			PlacementId:      p.ID.String(),
			DeploymentId:     id.String(),
			ObservedRevision: p.DesiredRevision,
			Stopped:          deployTimedOut(),
			ReadyReplicas:    1,
			Replicas: []*deploymentv1.Replica{
				{
					Uid:               "still-serving",
					DeploymentId:      deployments[0].String(),
					Ready:             true,
					State:             string(loco.ReplicaServing),
					PlacementRevision: firstRevision,
				},
			},
		}
		if i == 1 {
			report.ReadyReplicas = 0
			report.Replicas[0].Ready = false
			report.Replicas[0].State = string(loco.ReplicaStarting)
		}
		server.recordStatus(ctx, f.clusterID, 0, report)
	}
	prune := genDb.PruneDeploymentHistoryParams{ResourceID: f.resourceID, EnvironmentID: f.envID, Keep: 0}
	if deleted, err := f.queries.PruneDeploymentHistory(ctx, prune); err != nil || deleted != 0 {
		t.Fatalf("pruned observed/serving deployments: %d, %v", deleted, err)
	}
	candidates, err := f.queries.ListDeletableBuildImages(
		ctx,
		genDb.ListDeletableBuildImagesParams{Keep: 0, MaxBuilds: 10},
	)
	if err != nil || len(candidates) != 0 {
		t.Fatalf("image candidates=%+v, %v", candidates, err)
	}
	report.ReadyReplicas = 1
	report.Replicas[0].Ready = true
	report.Replicas[0].State = string(loco.ReplicaServing)
	server.recordStatus(ctx, f.clusterID, 0, report)
	assertServingDeployments(t, f, deployments[2], deployments[0])
	report.ReadyReplicas = 0
	report.Replicas[0].Ready = false
	report.Replicas[0].State = string(loco.ReplicaStopped)
	server.recordStatus(ctx, f.clusterID, 0, report)
	if deleted, pruneErr := f.queries.PruneDeploymentHistory(ctx, prune); pruneErr != nil || deleted != 1 {
		t.Fatalf("terminal replica retained its old deployment: %d, %v", deleted, pruneErr)
	}
	candidates, err = f.queries.ListDeletableBuildImages(
		ctx,
		genDb.ListDeletableBuildImagesParams{Keep: 0, MaxBuilds: 10},
	)
	if err != nil || len(candidates) != 1 {
		t.Fatalf("terminal replica retained its old image: %+v, %v", candidates, err)
	}

	p := f.placement(t, f.clusterID)
	server.recordStatus(ctx, f.clusterID, 0, &agentv1.PlacementStatus{
		PlacementId: p.ID.String(), DeploymentId: deployments[2].String(), ObservedRevision: p.DesiredRevision,
	})
	if deleted, pruneErr := f.queries.PruneDeploymentHistory(ctx, prune); pruneErr != nil || deleted != 1 {
		t.Fatalf("obsolete observations retained: %d, %v", deleted, pruneErr)
	}
	candidates, err = f.queries.ListDeletableBuildImages(
		ctx,
		genDb.ListDeletableBuildImagesParams{Keep: 0, MaxBuilds: 10},
	)
	if err != nil || len(candidates) != 2 {
		t.Fatalf("released image candidates=%+v, %v", candidates, err)
	}
}

func insertObservedBuild(t *testing.T, f *deployFixture, deployment uuid.UUID, digest string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := f.pool.Exec(t.Context(), `INSERT INTO builds
(id,resource_id,cluster_id,status,source_type,source_key,source_size,dockerfile_path,
 image_repository,image_digest,requested_by_audit_id,finished_at,platform)
VALUES($1,$2,$3,'succeeded','upload',$1::uuid::text,10,'Dockerfile','registry.test/app',$4,$5,NOW(),$6)`,
		id, f.resourceID, f.clusterID, digest, f.requestedBy, testPlatform); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(),
		`UPDATE deployments SET image_repository='registry.test/app', image_digest=$2 WHERE id=$1`,
		deployment, digest); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestZeroReadyObservedContextRetainsArtifactsForLateReadyReport(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	observed, err := f.deploy(ctx, staticSpec)
	if err != nil {
		t.Fatal(err)
	}
	build := insertObservedBuild(t, f, observed, "sha256:"+strings.Repeat("c", 64))
	p := f.placement(t, f.clusterID)
	report := &agentv1.PlacementStatus{
		PlacementId: p.ID.String(), DeploymentId: observed.String(), ObservedRevision: p.DesiredRevision,
	}
	server := f.agentServer()
	server.recordStatus(ctx, f.clusterID, 0, report)
	desired, err := f.deploy(ctx, staticSpec)
	if err != nil {
		t.Fatal(err)
	}
	assertServingDeployments(t, f, desired)
	prune := genDb.PruneDeploymentHistoryParams{ResourceID: f.resourceID, EnvironmentID: f.envID, Keep: 0}
	if deleted, pruneErr := f.queries.PruneDeploymentHistory(ctx, prune); pruneErr != nil || deleted != 0 {
		t.Fatalf("zero-ready context was pruned: %d, %v", deleted, pruneErr)
	}
	candidates, err := f.queries.ListDeletableBuildImages(
		ctx,
		genDb.ListDeletableBuildImagesParams{Keep: 0, MaxBuilds: 10},
	)
	if err != nil || len(candidates) != 0 {
		t.Fatalf("observed context image became deletable: %+v, %v", candidates, err)
	}
	report.ReadyReplicas = 1
	report.Replicas = []*deploymentv1.Replica{{Uid: "late-ready", DeploymentId: observed.String(), Ready: true,
		State: string(loco.ReplicaServing), PlacementRevision: p.DesiredRevision}}
	server.recordStatus(ctx, f.clusterID, 0, report)
	assertServingDeployments(t, f, desired, observed)
	current := f.placement(t, f.clusterID)
	server.recordStatus(ctx, f.clusterID, 0, &agentv1.PlacementStatus{
		PlacementId: current.ID.String(), DeploymentId: desired.String(), ObservedRevision: current.DesiredRevision,
	})
	if _, pruneErr := f.queries.PruneDeploymentHistory(ctx, genDb.PruneDeploymentHistoryParams{
		ResourceID: f.resourceID, EnvironmentID: f.envID, Keep: 0,
	}); pruneErr != nil {
		t.Fatal(pruneErr)
	}
	candidates, err = f.queries.ListDeletableBuildImages(
		ctx,
		genDb.ListDeletableBuildImagesParams{Keep: 0, MaxBuilds: 10},
	)
	if err != nil || len(candidates) != 1 || candidates[0].ID != build {
		t.Fatalf("superseded context image stayed pinned: %+v, %v", candidates, err)
	}
}

func TestObservationDeploymentMustBelongToPlacement(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatal(err)
	}
	p := f.placement(t, f.clusterID)
	foreignResource := f.otherResource(t, "foreign")
	var foreign uuid.UUID
	err := f.pool.QueryRow(t.Context(), `
WITH d AS (
    INSERT INTO deployments(resource_id,status,trigger,environment_id,spec,spec_version,requested_by_audit_id)
    SELECT $2,d.status,d.trigger,d.environment_id,d.spec,d.spec_version,d.requested_by_audit_id
    FROM deployments d WHERE d.resource_id=$1 RETURNING id
), dp AS (
    INSERT INTO deployment_placements(deployment_id,cluster_id,region,desired_replicas,status,image)
    SELECT d.id,$3,$4,1,'deploying','' FROM d
)
SELECT id FROM d`, f.resourceID, foreignResource, f.clusterID, testRegion).Scan(&foreign)
	if err != nil {
		t.Fatal(err)
	}
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, &agentv1.PlacementStatus{
		PlacementId:      p.ID.String(),
		DeploymentId:     foreign.String(),
		ObservedRevision: p.DesiredRevision,
		ReadyReplicas:    1,
	})
	after := f.placement(t, f.clusterID)
	if after.ObservedRevision != 0 || after.ReadyReplicas != 0 {
		t.Fatalf("foreign deployment advanced observation: %+v", after)
	}
}

func TestServingObservationSpansBuildAndRetiringCluster(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	first, err := f.deploy(ctx, staticSpec)
	if err != nil {
		t.Fatal(err)
	}
	build := insertObservedBuild(t, f, first, "sha256:"+strings.Repeat("d", 64))
	old := f.placement(t, f.clusterID)
	server := f.agentServer()
	server.recordStatus(ctx, f.clusterID, 0, &agentv1.PlacementStatus{
		PlacementId: old.ID.String(), DeploymentId: first.String(), ObservedRevision: old.DesiredRevision,
		ReadyReplicas: 1, Available: true, Healthy: true, Deployed: true,
		Replicas: []*deploymentv1.Replica{{Uid: "old-region-pod", DeploymentId: first.String(), Ready: true,
			State: string(loco.ReplicaServing), PlacementRevision: old.DesiredRevision}},
	})
	params := f.paramsFor(f.otherCluster)
	params.Status = genDb.DeploymentStatusBuilding
	building, err := f.queries.CreateDeployment(ctx, params.CreateDeploymentParams)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.queries.CreateDeploymentPlacement(ctx, genDb.CreateDeploymentPlacementParams{
		DeploymentID: building, ClusterID: f.otherCluster, Region: testRegion, DesiredReplicas: 1,
		Status: genDb.PlacementStatusPending,
	}); err != nil {
		t.Fatal(err)
	}
	assertServingDeployments(t, f, building, first)
	if _, statusErr := (&ResourceServer{queries: f.queries}).environmentStatuses(
		ctx,
		[]uuid.UUID{f.resourceID},
	); statusErr != nil {
		t.Fatalf("pending build prevented loading the resource: %v", statusErr)
	}

	next, err := f.deployTo(ctx, f.otherCluster, staticSpec)
	if err != nil {
		t.Fatal(err)
	}
	retiring := f.placement(t, f.clusterID)
	if !retiring.DesiredDeleted {
		t.Fatal("old cluster placement was not retired")
	}
	assertServingDeployments(t, f, next, first)
	current := f.placement(t, f.otherCluster)
	server.recordStatus(ctx, f.otherCluster, 0, &agentv1.PlacementStatus{
		PlacementId: current.ID.String(), DeploymentId: next.String(), ObservedRevision: current.DesiredRevision,
		ReadyReplicas: 1, Available: true, Healthy: true, Deployed: true,
		Replicas: []*deploymentv1.Replica{{Uid: "new-region-pod", DeploymentId: next.String(), Ready: true,
			State: string(loco.ReplicaServing), PlacementRevision: current.DesiredRevision}},
	})
	assertServingDeployments(t, f, next, first, next)
	candidates, err := f.queries.ListDeletableBuildImages(
		ctx,
		genDb.ListDeletableBuildImagesParams{Keep: 0, MaxBuilds: 10},
	)
	if err != nil || len(candidates) != 0 {
		t.Fatalf("retiring cluster's image became deletable before cleanup ACK: %+v, %v", candidates, err)
	}
	server.recordApplied(ctx, f.clusterID, &agentv1.Applied{
		PlacementId: retiring.ID.String(), Revision: retiring.DesiredRevision,
	})
	assertServingDeployments(t, f, next, next)
	if _, pruneErr := f.queries.PruneDeploymentHistory(ctx, genDb.PruneDeploymentHistoryParams{
		ResourceID: f.resourceID, EnvironmentID: f.envID, Keep: 0,
	}); pruneErr != nil {
		t.Fatal(pruneErr)
	}
	candidates, err = f.queries.ListDeletableBuildImages(
		ctx,
		genDb.ListDeletableBuildImagesParams{Keep: 0, MaxBuilds: 10},
	)
	if err != nil || len(candidates) != 1 || candidates[0].ID != build {
		t.Fatalf("retired cluster's image stayed pinned after cleanup ACK: %+v, %v", candidates, err)
	}
}

func TestSuspensionInvalidatesServingObservationUntilNewReport(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := t.Context()
	id, err := f.deploy(ctx, staticSpec)
	if err != nil {
		t.Fatal(err)
	}
	p := f.placement(t, f.clusterID)
	report := &agentv1.PlacementStatus{
		PlacementId: p.ID.String(), DeploymentId: id.String(), ObservedRevision: p.DesiredRevision,
		ReadyReplicas: 1, Available: true, Healthy: true, Deployed: true,
		Replicas: []*deploymentv1.Replica{{Uid: "suspended-pod", DeploymentId: id.String(), Ready: true,
			State: string(loco.ReplicaServing), PlacementRevision: p.DesiredRevision}},
	}
	f.agentServer().recordStatus(ctx, f.clusterID, 0, report)
	assertServingDeployments(t, f, id, id)
	var organization uuid.UUID
	if err := f.pool.QueryRow(ctx, `SELECT w.org_id FROM resources r JOIN workspaces w ON w.id=r.workspace_id
WHERE r.id=$1`, f.resourceID).Scan(&organization); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE organizations SET suspended_at=NOW(), suspension_reason='fixture'
WHERE id=$1`, organization); err != nil {
		t.Fatal(err)
	}
	if _, err := f.queries.SuspendOrgPlacements(ctx, organization); err != nil {
		t.Fatal(err)
	}
	assertServingDeployments(t, f, id)
	if _, err := f.pool.Exec(ctx, `UPDATE organizations SET suspended_at=NULL, suspension_reason=NULL
WHERE id=$1`, organization); err != nil {
		t.Fatal(err)
	}
	if _, err := f.queries.ResumeOrgPlacements(ctx, organization); err != nil {
		t.Fatal(err)
	}
	assertServingDeployments(t, f, id)
	current := f.placement(t, f.clusterID)
	report.ObservedRevision = current.DesiredRevision
	f.agentServer().recordStatus(ctx, f.clusterID, 0, report)
	assertServingDeployments(t, f, id, id)
}

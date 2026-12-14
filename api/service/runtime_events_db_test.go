package service

import (
	"strings"
	"sync"
	"testing"

	"time"

	"google.golang.org/protobuf/proto"

	"github.com/google/uuid"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func (f *deployFixture) eventCount(t *testing.T, kind string) int {
	t.Helper()
	var n int
	const query = `SELECT count(*) FROM events WHERE resource_id=$1 AND type=$2`
	if err := f.pool.QueryRow(t.Context(), query, f.resourceID, kind).Scan(&n); err != nil {
		t.Fatalf("count %s events: %v", kind, err)
	}
	return n
}

const (
	restartDetail  = "container exited with code 42"
	restartMessage = "A replica keeps restarting. Check its logs."
)

func TestRuntimeEventsTransitionsAndConcurrentReplay(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatal(err)
	}
	placement := f.placement(t, f.clusterID)
	report := &agentv1.PlacementStatus{
		PlacementId:      placement.ID.String(),
		ObservedRevision: placement.DesiredRevision,
		Available:        true,
		Healthy:          true,
		Deployed:         true,
		Problem: &agentv1.ProblemReport{
			Reason: string(locov1alpha1.ProblemRestarting),
			Detail: restartDetail,
		},
	}
	resource, err := f.queries.GetResourceByID(t.Context(), f.resourceID)
	if err != nil {
		t.Fatal(err)
	}
	var webhookID uuid.UUID
	if queryErr := f.pool.QueryRow(
		t.Context(),
		`INSERT INTO webhooks (kind,workspace_id,url,provider,kek_id,wrapped_dek,secret,event_types)
 VALUES ('workspace',$1,'https://hooks.example.test/runtime','test','k1','\x00','\x00',$2) RETURNING id`,
		resource.WorkspaceID,
		[]string{events.ResourceDegraded, events.ResourceRecovered},
	).Scan(&webhookID); queryErr != nil {
		t.Fatal(queryErr)
	}
	start := time.Now().Add(-time.Second)
	// Separate servers model API replicas; row locking must deduplicate their reports.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { f.agentServer().recordStatus(t.Context(), f.clusterID, 0, report) })
	}
	wg.Wait()
	server := f.agentServer()
	server.recordStatus(t.Context(), f.clusterID, 0, report)
	report.Problem = &agentv1.ProblemReport{Reason: string(locov1alpha1.ProblemImagePullFailed)}
	server.recordStatus(t.Context(), f.clusterID, 0, report)
	report.Problem = nil
	server.recordStatus(t.Context(), f.clusterID, 0, report)
	server.recordStatus(t.Context(), f.clusterID, 0, report)

	parents, err := f.queries.GetWorkspaceOrganizationIDByResourceID(t.Context(), f.resourceID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := scopedPrincipal(t, genDb.EntityTypeSystem, uuid.Nil, genDb.ScopeAdmin)
	eventServer := NewEventServer(f.pool, f.queries, idleNotifier())
	req := &eventv1.ListEventsRequest{
		OrgId:         parents.OrgID.String(),
		WorkspaceId:   parents.WorkspaceID.String(),
		ResourceId:    f.resourceID.String(),
		EnvironmentId: f.envID.String(),
		Filter:        &eventv1.EventFilter{Types: []string{events.ResourceDegraded, events.ResourceRecovered}},
		StartTime:     timestamppb.New(start),
		EndTime:       timestamppb.New(time.Now().Add(time.Second)),
		PageSize:      2,
	}
	first, err := eventServer.ListEvents(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.GetEvents()) != 2 || first.GetEvents()[0].GetType() != events.ResourceRecovered ||
		first.GetNextPageToken() == "" {
		t.Fatalf("first = %v", first)
	}
	req.PageToken = first.GetNextPageToken()
	second, err := eventServer.ListEvents(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.GetEvents()) != 1 ||
		second.GetEvents()[0].GetReason() != string(
			locov1alpha1.ProblemRestarting,
		) ||
		second.GetNextPageToken() != "" {
		t.Fatalf("second = %v", second)
	}
	for _, event := range append(first.Events, second.GetEvents()...) {
		if event.GetEnvironmentId() != f.envID.String() || event.GetResourceId() != f.resourceID.String() {
			t.Fatalf("scope = %v", event)
		}
		agent := &eventv1.Producer{Type: string(genDb.ProducerTypeAgent), Id: f.clusterID.String()}
		if !proto.Equal(event.GetProducer(), agent) {
			t.Fatalf("producer = %v, want the agent on %s", event.GetProducer(), f.clusterID)
		}
		if event.GetReason() == string(locov1alpha1.ProblemRestarting) &&
			(event.GetMessage() != restartMessage || event.GetData().GetFields()["detail"].GetStringValue() != restartDetail) {
			t.Fatalf("degradation message = %v, want %q", event, restartMessage)
		}
	}
	var deliveries int
	if queryErr := f.pool.QueryRow(t.Context(), "SELECT count(*) FROM webhook_deliveries WHERE webhook_id=$1", webhookID).
		Scan(&deliveries); queryErr != nil {
		t.Fatal(queryErr)
	}
	if deliveries != 3 {
		t.Fatalf("webhook deliveries = %d, want 3", deliveries)
	}
	req.PageToken = ""
	req.EnvironmentId = uuid.NewString()
	empty, err := eventServer.ListEvents(ctx, req)
	if err != nil || len(empty.GetEvents()) != 0 {
		t.Fatalf("environment filter = %v, %v", empty, err)
	}
	req.EnvironmentId = f.envID.String()
	req.StartTime = timestamppb.New(time.Now().Add(time.Hour))
	req.EndTime = timestamppb.New(time.Now().Add(2 * time.Hour))
	empty, err = eventServer.ListEvents(ctx, req)
	if err != nil || len(empty.GetEvents()) != 0 {
		t.Fatalf("time filter = %v, %v", empty, err)
	}
	// A report from an older revision, or another cluster, cannot resurrect the problem.
	report.Problem = &agentv1.ProblemReport{Reason: string(locov1alpha1.ProblemRestarting)}
	report.ObservedRevision = 0
	server.recordStatus(t.Context(), f.clusterID, 0, report)
	report.ObservedRevision = placement.DesiredRevision
	server.recordStatus(t.Context(), f.otherCluster, 0, report)
	if stored := f.placement(t, f.clusterID).ProblemReason; stored != "" {
		t.Fatalf("stale report changed condition: %q", stored)
	}
}

func TestListRuntimeEventTimeBoundariesAtEveryScope(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatal(err)
	}
	placement := f.placement(t, f.clusterID)
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, &agentv1.PlacementStatus{
		PlacementId:      placement.ID.String(),
		ObservedRevision: placement.DesiredRevision,
		Available:        true,
		Healthy:          true,
		Deployed:         true,
		Problem:          &agentv1.ProblemReport{Reason: string(locov1alpha1.ProblemOutOfMemory)},
	})
	parents, err := f.queries.GetWorkspaceOrganizationIDByResourceID(t.Context(), f.resourceID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := scopedPrincipal(t, genDb.EntityTypeSystem, uuid.Nil, genDb.ScopeAdmin)
	server := NewEventServer(f.pool, f.queries, idleNotifier())
	req := &eventv1.ListEventsRequest{OrgId: parents.OrgID.String(), WorkspaceId: parents.WorkspaceID.String(),
		ResourceId: f.resourceID.String(), EnvironmentId: f.envID.String(),
		Filter: &eventv1.EventFilter{Types: []string{events.ResourceDegraded}}}
	response, err := server.ListEvents(ctx, req)
	if err != nil || len(response.GetEvents()) != 1 {
		t.Fatalf("initial = %v (%v)", response, err)
	}
	at := response.GetEvents()[0].GetOccurredAt()
	scopes := []genDb.EntityType{genDb.EntityTypeResource, genDb.EntityTypeWorkspace, genDb.EntityTypeOrganization}
	for _, scope := range scopes {
		if scope == genDb.EntityTypeWorkspace {
			req.ResourceId = ""
		}
		if scope == genDb.EntityTypeOrganization {
			req.WorkspaceId = ""
		}
		req.StartTime = at
		req.EndTime = nil
		included, listErr := server.ListEvents(ctx, req)
		if listErr != nil || len(included.GetEvents()) != 1 {
			t.Fatalf("%s inclusive start = %v (%v)", scope, included, listErr)
		}
		req.StartTime = nil
		req.EndTime = at
		excluded, listErr := server.ListEvents(ctx, req)
		if listErr != nil || len(excluded.GetEvents()) != 0 {
			t.Fatalf("%s exclusive end = %v (%v)", scope, excluded, listErr)
		}
	}
}

func TestSupersededSyncCannotReopenARecoveredRuntimeCondition(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatal(err)
	}
	placement := f.placement(t, f.clusterID)
	oldServer, newServer := f.agentServer(), f.agentServer()
	report := &agentv1.PlacementStatus{PlacementId: placement.ID.String(), ObservedRevision: placement.DesiredRevision,
		Available: true,
		Healthy:   true,
		Deployed:  true,
		Problem:   &agentv1.ProblemReport{Reason: string(locov1alpha1.ProblemRestarting)}}
	oldServer.recordStatus(t.Context(), f.clusterID, 0, report)
	// The old handler passed its preflight before the new stream connected.
	if err := oldServer.checkSyncGeneration(t.Context(), f.clusterID, 0); err != nil {
		t.Fatal(err)
	}
	generation, err := f.queries.BeginClusterSync(t.Context(), f.clusterID)
	if err != nil {
		t.Fatal(err)
	}
	report.Problem = nil
	newServer.recordStatus(t.Context(), f.clusterID, generation, report)
	// The old handler resumes at the same placement revision after recovery.
	report.Problem = &agentv1.ProblemReport{Reason: string(locov1alpha1.ProblemRestarting)}
	oldServer.recordStatus(t.Context(), f.clusterID, 0, report)
	if stored := f.placement(t, f.clusterID).ProblemReason; stored != "" {
		t.Fatalf("old stream reopened %q", stored)
	}
	if count := f.eventCount(t, events.ResourceDegraded); count != 1 {
		t.Fatalf("degradation events = %d, want 1", count)
	}
}

func TestRuntimeEventsDuringRollout(t *testing.T) {
	t.Parallel()
	for _, status := range []genDb.DeploymentStatus{
		genDb.DeploymentStatusBuilding, genDb.DeploymentStatusDeploying, genDb.DeploymentStatusFailed,
	} {
		t.Run(string(status), func(t *testing.T) {
			f := newDeployFixture(t)
			id, err := f.deploy(t.Context(), staticSpec)
			if err != nil {
				t.Fatal(err)
			}
			if _, updateErr := f.pool.Exec(
				t.Context(),
				`UPDATE placements SET status=CASE WHEN $2::text='building' THEN 'pending'::placement_status ELSE
    $2::text::placement_status END WHERE deployment_id=$1`,
				id,
				status,
			); updateErr != nil {
				t.Fatal(updateErr)
			}
			p := f.placement(t, f.clusterID)
			report := &agentv1.PlacementStatus{PlacementId: p.ID.String(), ObservedRevision: p.DesiredRevision,
				Problem: &agentv1.ProblemReport{Reason: string(locov1alpha1.ProblemRestarting)}}
			f.agentServer().recordStatus(t.Context(), f.clusterID, 0, report)
			generation, err := f.queries.BeginClusterSync(t.Context(), f.clusterID)
			if err != nil {
				t.Fatal(err)
			}
			server := f.agentServer()
			server.recordStatus(t.Context(), f.clusterID, generation, report)
			report.Problem = nil
			report.Available = true
			server.recordStatus(t.Context(), f.clusterID, generation, report)
			server.recordStatus(t.Context(), f.clusterID, generation, report)
			for _, kind := range []string{events.ResourceDegraded, events.ResourceRecovered} {
				if count := f.eventCount(t, kind); count != 1 {
					t.Fatalf("%s events = %d, want 1", kind, count)
				}
			}
		})
	}
}

func TestProblemEventsAcrossPlacementRevisions(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatal(err)
	}
	p := f.placement(t, f.clusterID)
	report := &agentv1.PlacementStatus{
		PlacementId:      strings.ToUpper(p.ID.String()),
		ObservedRevision: p.DesiredRevision,
		Available:        true,
		Healthy:          true,
		Deployed:         true,
		Problem: &agentv1.ProblemReport{
			Reason: string(locov1alpha1.ProblemRestarting),
			Detail: restartDetail,
		},
	}
	server := f.agentServer()
	server.recordStatus(t.Context(), f.clusterID, 0, report)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatal(err)
	}
	report.ObservedRevision = f.placement(t, f.clusterID).DesiredRevision
	server.recordStatus(t.Context(), f.clusterID, 0, report)
	report.Problem = nil
	server.recordStatus(t.Context(), f.clusterID, 0, report)
	server.recordStatus(t.Context(), f.clusterID, 0, report)
	for _, kind := range []string{events.ResourceDegraded, events.ResourceRecovered} {
		if count := f.eventCount(t, kind); count != 1 {
			t.Fatalf("%s events=%d", kind, count)
		}
	}
}

// TestRecoveredWaitsForTheNextRevisionToServe deploys over a degraded revision. The new
// revision's first report has no problem yet, which is not a recovery until it serves.
func TestRecoveredWaitsForTheNextRevisionToServe(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatal(err)
	}
	p := f.placement(t, f.clusterID)
	server := f.agentServer()
	report := &agentv1.PlacementStatus{PlacementId: p.ID.String(), ObservedRevision: p.DesiredRevision,
		Available: true, Problem: &agentv1.ProblemReport{Reason: string(locov1alpha1.ProblemUncleanShutdown)}}
	server.recordStatus(t.Context(), f.clusterID, 0, report)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatal(err)
	}
	report.ObservedRevision = f.placement(t, f.clusterID).DesiredRevision
	report.Available = false
	report.Problem = nil
	server.recordStatus(t.Context(), f.clusterID, 0, report)
	if count := f.eventCount(t, events.ResourceRecovered); count != 0 {
		t.Fatalf("recovered events before the new revision serves=%d, want 0", count)
	}
	report.Available = true
	server.recordStatus(t.Context(), f.clusterID, 0, report)
	for _, kind := range []string{events.ResourceDegraded, events.ResourceRecovered} {
		if count := f.eventCount(t, kind); count != 1 {
			t.Fatalf("%s events=%d, want 1", kind, count)
		}
	}
}

func TestProblemEventsWithPrunedDeploymentHistory(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	previous, err := f.deploy(t.Context(), staticSpec)
	if err != nil {
		t.Fatal(err)
	}
	p := f.placement(t, f.clusterID)
	server := f.agentServer()
	report := &agentv1.PlacementStatus{PlacementId: p.ID.String(), ObservedRevision: p.DesiredRevision,
		Stopped: deployTimedOut(), Problem: &agentv1.ProblemReport{Reason: string(locov1alpha1.ProblemRestarting)}}
	server.recordStatus(t.Context(), f.clusterID, 0, report)
	for range 3 {
		if _, deployErr := f.deploy(t.Context(), staticSpec); deployErr != nil {
			t.Fatal(deployErr)
		}
	}
	p = f.placement(t, f.clusterID)
	report.ObservedRevision = p.DesiredRevision - 1
	server.recordStatus(t.Context(), f.clusterID, 0, report)
	if _, deleteErr := f.queries.MarkPlacementDeleted(
		t.Context(),
		genDb.MarkPlacementDeletedParams{EnvironmentID: f.envID,
			ResourceID: f.resourceID, ClusterID: f.clusterID,
		},
	); deleteErr != nil {
		t.Fatal(deleteErr)
	}
	prune := genDb.PruneDeploymentHistoryParams{ResourceID: f.resourceID, EnvironmentID: f.envID, Keep: 0}
	if _, pruneErr := f.queries.PruneDeploymentHistory(t.Context(), prune); pruneErr != nil {
		t.Fatal(pruneErr)
	}
	if f.deploymentExists(t, previous) {
		t.Fatal("the finished deployment survived pruning")
	}
	if _, deployErr := f.deploy(t.Context(), staticSpec); deployErr != nil {
		t.Fatal(deployErr)
	}
	current := f.placement(t, f.clusterID)
	if current.ID != p.ID {
		t.Fatalf("replacement placement=%s, want %s", current.ID, p.ID)
	}
	report.ObservedRevision = current.DesiredRevision
	server.recordStatus(t.Context(), f.clusterID, 0, report)
	report.Problem = nil
	report.Stopped = nil
	report.Available = true
	server.recordStatus(t.Context(), f.clusterID, 0, report)
	for _, kind := range []string{events.ResourceDegraded, events.ResourceRecovered} {
		if count := f.eventCount(t, kind); count != 1 {
			t.Fatalf("%s events=%d", kind, count)
		}
	}
}

func TestProblemEventsForARecreatedPlacement(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatal(err)
	}
	p := f.placement(t, f.clusterID)
	server := f.agentServer()
	report := &agentv1.PlacementStatus{PlacementId: p.ID.String(), ObservedRevision: p.DesiredRevision,
		Stopped: deployTimedOut(), Problem: &agentv1.ProblemReport{Reason: string(locov1alpha1.ProblemRestarting)}}
	server.recordStatus(t.Context(), f.clusterID, 0, report)
	removed, err := f.queries.MarkPlacementDeleted(
		t.Context(),
		genDb.MarkPlacementDeletedParams{EnvironmentID: f.envID, ResourceID: f.resourceID, ClusterID: f.clusterID},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 {
		t.Fatalf("deleted placements=%v", removed)
	}
	if _, err = f.queries.DeleteAppliedPlacement(
		t.Context(),
		genDb.DeleteAppliedPlacementParams{
			ID:              p.ID,
			ClusterID:       f.clusterID,
			DesiredRevision: removed[0].DesiredRevision,
		},
	); err != nil {
		t.Fatal(err)
	}
	if _, err = f.deploy(t.Context(), staticSpec); err != nil {
		t.Fatal(err)
	}
	p = f.placement(t, f.clusterID)
	report.PlacementId = p.ID.String()
	report.ObservedRevision = p.DesiredRevision
	server.recordStatus(t.Context(), f.clusterID, 0, report)
	if count := f.eventCount(t, events.ResourceDegraded); count != 2 {
		t.Fatalf("degraded events=%d", count)
	}
}

func TestRuntimeEventsCarryTheirDeploymentID(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	id, err := f.deploy(t.Context(), staticSpec)
	if err != nil {
		t.Fatal(err)
	}
	placement := f.placement(t, f.clusterID)
	report := &agentv1.PlacementStatus{
		PlacementId: placement.ID.String(), ObservedRevision: placement.DesiredRevision,
		Available: true, Healthy: true, Deployed: true,
		Problem: &agentv1.ProblemReport{Reason: string(locov1alpha1.ProblemOutOfMemory)},
	}
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, report)
	report.Problem = nil
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, report)

	parents, err := f.queries.GetWorkspaceOrganizationIDByResourceID(t.Context(), f.resourceID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := scopedPrincipal(t, genDb.EntityTypeSystem, uuid.Nil, genDb.ScopeAdmin)
	listed, err := NewEventServer(f.pool, f.queries, idleNotifier()).ListEvents(ctx, &eventv1.ListEventsRequest{
		OrgId: parents.OrgID.String(), ResourceId: f.resourceID.String(),
	})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, event := range listed.GetEvents() {
		switch event.GetType() {
		case events.ResourceDegraded, events.ResourceRecovered, events.DeploymentReady:
			seen[event.GetType()] = true
			if event.GetDeploymentId() != id.String() {
				t.Errorf("%s deployment_id = %q, want %s", event.GetType(), event.GetDeploymentId(), id)
			}
		}
	}
	for _, kind := range []string{events.ResourceDegraded, events.ResourceRecovered, events.DeploymentReady} {
		if !seen[kind] {
			t.Errorf("no %s event listed", kind)
		}
	}
}

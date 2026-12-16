package service

import (
	"encoding/json"
	"reflect"
	"sync"
	"testing"

	loco "github.com/team-loco/loco/k8sapi/v1alpha1"

	"github.com/google/uuid"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
)

const (
	failedDeployMessage = "the new version stopped before it became ready"
	failedDeployUser    = "Deploy Owner"
	failedDeployBuild   = "01a1de35-0000-7000-8000-000000000001"
)

type deploymentFailedEvent struct {
	producer   genDb.ProducerType
	producerID *uuid.UUID
	envID      uuid.UUID
	reason     string
	message    string
	data       map[string]any
}

func (f *deployFixture) deploymentFailedEvents(t *testing.T, id uuid.UUID) []deploymentFailedEvent {
	t.Helper()
	rows, err := f.pool.Query(t.Context(),
		`SELECT producer_type, producer_id, environment_id, reason, message, data FROM events
		 WHERE type = $1 AND subject_type = $2 AND subject_id = $3 ORDER BY seq`,
		events.DeploymentFailed, events.SubjectDeployment, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []deploymentFailedEvent
	for rows.Next() {
		var ev deploymentFailedEvent
		var raw []byte
		if scanErr := rows.Scan(
			&ev.producer,
			&ev.producerID,
			&ev.envID,
			&ev.reason,
			&ev.message,
			&raw,
		); scanErr != nil {
			t.Fatal(scanErr)
		}
		if jsonErr := json.Unmarshal(raw, &ev.data); jsonErr != nil {
			t.Fatal(jsonErr)
		}
		out = append(out, ev)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		t.Fatal(rowsErr)
	}
	return out
}

// deployAs creates a deployment of a build that the given user or API token requested.
func (f *deployFixture) deployAs(
	t *testing.T,
	actorType genDb.DeploymentActorType,
	actorID uuid.UUID,
) uuid.UUID {
	t.Helper()
	requested := f.requestedAs(t, actorType, actorID)
	if _, err := f.pool.Exec(
		t.Context(),
		`INSERT INTO builds(platform, id,resource_id,status,source_type,source_key,source_size,
 dockerfile_path,image_repository,image_digest,requested_by_audit_id)
 VALUES ('linux/amd64', $1::uuid,$2,'succeeded','upload',$1::uuid::text,1,
 'Dockerfile','registry.test/svc','sha256:0',$3)
 ON CONFLICT DO NOTHING`,
		uuid.MustParse(failedDeployBuild),
		f.resourceID,
		requested,
	); err != nil {
		t.Fatal(err)
	}
	var id uuid.UUID
	err := withTx(t.Context(), f.pool, func(qtx *genDb.Queries) error {
		counts, err := f.counts(t.Context(), qtx)
		if err != nil {
			return err
		}
		params := f.paramsFor(f.clusterID)
		params.RequestedByAuditID = requested
		// Each call rolls the same build out again, which only a redeploy does.
		params.Trigger = genDb.DeploymentTriggerRedeploy
		params.Spec = []byte(
			`{"platform":"linux/amd64","build":{"type":"dockerfile","image":"registry.test/svc@sha256:0","buildId":"` +
				failedDeployBuild + `"}}`,
		)
		id, err = recordTestDeployment(t.Context(), qtx, counts, params, staticSpec)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// requestedAs commits a deployment.requested audit record by the fixture's user or one of its
// resource's API tokens, named as they are now.
func (f *deployFixture) requestedAs(t *testing.T, actorType genDb.DeploymentActorType, actorID uuid.UUID) uuid.UUID {
	t.Helper()
	query := `INSERT INTO audit_log
 (action, principal_type, principal_id, principal_name, principal_email, credential_type)
 SELECT 'deployment.requested', 'user', id, COALESCE(name, ''), email, 'cli_session' FROM users WHERE id = $1
 RETURNING id`
	if actorType == genDb.DeploymentActorTypeApiToken {
		query = `INSERT INTO audit_log (action, principal_type, principal_id, principal_name, credential_type,
 credential_id, credential_name, token_owner_type, token_owner_id)
 SELECT 'deployment.requested', 'api_token', id, name, 'api_token', id, name, entity_type, entity_id
 FROM api_tokens WHERE id = $1
 RETURNING id`
	}
	var id uuid.UUID
	if err := f.pool.QueryRow(t.Context(), query, actorID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (f *deployFixture) nameUser(t *testing.T) {
	t.Helper()
	query := `UPDATE users SET name = $1 WHERE id = $2`
	if _, err := f.pool.Exec(t.Context(), query, failedDeployUser, f.userID); err != nil {
		t.Fatal(err)
	}
}

// apiToken creates an API token on the fixture resource, created by the fixture user.
func (f *deployFixture) apiToken(t *testing.T) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := f.pool.QueryRow(t.Context(),
		`INSERT INTO api_tokens (display_suffix, token_hash, name, entity_type, entity_id,
 scopes, created_by, expires_at)
		 VALUES ('test', 'hash', 'ci', 'resource', $1, '[]', $2, NOW() + INTERVAL '1 day') RETURNING id`,
		f.resourceID, f.userID,
	).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func wantDeploymentFailedData(
	t *testing.T, f *deployFixture, got deploymentFailedEvent, id uuid.UUID, message, detail string,
) {
	t.Helper()
	if got.producer != genDb.ProducerTypeAgent || !sameID(got.producerID, &f.clusterID) {
		t.Fatalf("deployment.failed producer %s/%v, want the agent on %s", got.producer, got.producerID, f.clusterID)
	}
	if got.message != message {
		t.Fatalf("deployment.failed message %q, want %q", got.message, message)
	}
	want := map[string]any{
		events.FieldDeploymentID:  id.String(),
		events.FieldResourceID:    f.resourceID.String(),
		events.FieldEnvironmentID: f.envID.String(),
		events.FieldBuildID:       failedDeployBuild,
		events.FieldRegions:       []any{f.paramsFor(f.clusterID).Region},
		events.FieldResourceName:  planSvc,
	}
	if detail != "" {
		want[events.FieldDetail] = detail
	}
	if !reflect.DeepEqual(got.data, want) {
		t.Fatalf("deployment.failed data = %v, want %v", got.data, want)
	}
}

func TestDeploymentFailedRecordedOnceAcrossRepeatedReports(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.nameUser(t)
	id := f.deployAs(t, genDb.DeploymentActorTypeUser, f.userID)
	placement := f.placement(t, f.clusterID)
	report := &agentv1.PlacementStatus{
		Problem: &agentv1.ProblemReport{
			Reason: string(loco.ProblemDeployTimeout),
			Detail: failedDeployMessage,
		},
		Stopped:          deployTimedOut(),
		PlacementId:      placement.ID.String(),
		ObservedRevision: placement.DesiredRevision,
	}
	// Separate servers model API replicas reporting the same failure concurrently.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { f.agentServer().recordStatus(t.Context(), f.clusterID, 0, report) })
	}
	wg.Wait()
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, report)

	if status := f.deploymentStatus(t, id); status != genDb.DeploymentStatusFailed {
		t.Fatalf("deployment status = %s, want failed", status)
	}
	got := f.deploymentFailedEvents(t, id)
	if len(got) != 1 {
		t.Fatalf("deployment.failed events = %d, want 1", len(got))
	}
	ev := got[0]
	if ev.envID != f.envID {
		t.Fatalf("deployment.failed environment %s, want %s", ev.envID, f.envID)
	}
	if ev.reason != string(loco.ProblemDeployTimeout) {
		t.Fatalf("deployment.failed reason %q, want %s", ev.reason, loco.ProblemDeployTimeout)
	}
	wantDeploymentFailedData(
		t,
		f,
		ev,
		id,
		"The new version did not become healthy within its deploy timeout, so Loco stopped it. "+
			"Check its replicas and logs, then redeploy.",
		failedDeployMessage,
	)
}

func TestDeploymentFailedFromApplyErrorNamesTheAgentNotTheToken(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.nameUser(t)
	tokenID := f.apiToken(t)
	id := f.deployAs(t, genDb.DeploymentActorTypeApiToken, tokenID)
	placement := f.placement(t, f.clusterID)
	server := f.agentServer()
	for range 3 {
		server.recordApplied(t.Context(), f.clusterID, 0, &agentv1.Applied{
			PlacementId: placement.ID.String(),
			Revision:    placement.DesiredRevision,
			Error:       failedDeployMessage,
		})
	}

	got := f.deploymentFailedEvents(t, id)
	if len(got) != 1 {
		t.Fatalf("deployment.failed events = %d, want 1", len(got))
	}
	wantDeploymentFailedData(t, f, got[0], id, failedDeployMessage, "")
	if got[0].reason != string(loco.ProblemApplyFailed) {
		t.Fatalf("deployment.failed reason %q, want %s", got[0].reason, loco.ProblemApplyFailed)
	}
}

func TestDeploymentFailedNotRecordedForOtherOutcomes(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	succeeded := f.deployAs(t, genDb.DeploymentActorTypeUser, f.userID)
	placement := f.placement(t, f.clusterID)
	f.agentServer().recordStatus(t.Context(), f.clusterID, 0, &agentv1.PlacementStatus{
		PlacementId:      placement.ID.String(),
		ObservedRevision: placement.DesiredRevision,
		Available:        true,
		Healthy:          true,
		Deployed:         true,
	})
	canceled := f.deployAs(t, genDb.DeploymentActorTypeUser, f.userID)
	latest := f.deployAs(t, genDb.DeploymentActorTypeUser, f.userID)
	for id, want := range map[uuid.UUID]genDb.DeploymentStatus{
		succeeded: genDb.DeploymentStatusRunning,
		canceled:  genDb.DeploymentStatusCanceled,
		latest:    genDb.DeploymentStatusDeploying,
	} {
		if status := f.deploymentStatus(t, id); status != want {
			t.Fatalf("deployment %s status = %s, want %s", id, status, want)
		}
		if got := f.deploymentFailedEvents(t, id); len(got) != 0 {
			t.Fatalf("deployment %s (%s) recorded deployment.failed: %v", id, want, got)
		}
	}
}

func TestDeploymentReadyRecordedOnceAcrossConcurrentReports(t *testing.T) {
	t.Parallel()
	for _, actor := range []genDb.DeploymentActorType{genDb.DeploymentActorTypeUser, genDb.DeploymentActorTypeApiToken} {
		t.Run(string(actor), func(t *testing.T) {
			f := newDeployFixture(t)
			f.nameUser(t)
			actorID := f.userID
			if actor == genDb.DeploymentActorTypeApiToken {
				actorID = f.apiToken(t)
			}
			id := f.deployAs(t, actor, actorID)
			stagingID := f.prepareStaging(t)
			f.deployStaging(t, stagingID)
			for _, environmentID := range []uuid.UUID{f.envID, stagingID} {
				deployment := f.activeDeployment(t, environmentID)
				clusterID := deployment.ClusterID
				placement := f.placementIn(t, environmentID, clusterID)
				report := &agentv1.PlacementStatus{
					PlacementId:      placement.ID.String(),
					ObservedRevision: placement.DesiredRevision,
					Available:        true,
					Healthy:          true,
					Deployed:         true,
				}
				var wg sync.WaitGroup
				for range 8 {
					wg.Go(func() { f.agentServer().recordStatus(t.Context(), clusterID, 0, report) })
				}
				wg.Wait()
				f.agentServer().recordStatus(t.Context(), clusterID, 0, report)
			}
			if status := f.deploymentStatus(t, id); status != genDb.DeploymentStatusRunning {
				t.Fatalf("deployment status = %s, want running", status)
			}
			event := wantEnvironmentEvent(t, f, f.resourceID, f.envID, "deployment.ready")
			wantEnvironmentEvent(t, f, f.resourceID, stagingID, "deployment.ready")
			if event.GetSubjectId() != id.String() || event.GetProducer().GetType() != string(genDb.ProducerTypeAgent) {
				t.Fatalf("deployment.ready producer = %v", event)
			}
			wantName := failedDeployUser
			if actor == genDb.DeploymentActorTypeApiToken {
				wantName = "ci"
			}
			initiator := event.GetInitiator()
			if initiator.GetType() != string(actor) {
				t.Errorf("deployment.ready initiator type = %q, want %s", initiator.GetType(), actor)
			}
			if initiator.GetId() != actorID.String() {
				t.Errorf("deployment.ready initiator ID = %q, want %s", initiator.GetId(), actorID)
			}
			if initiator.GetName() != wantName {
				t.Errorf("deployment.ready initiator name = %q, want %q", initiator.GetName(), wantName)
			}
			for key, want := range map[string]string{
				events.FieldBuildID: failedDeployBuild, events.FieldResourceName: planSvc,
			} {
				if got := event.GetData().GetFields()[key].GetStringValue(); got != want {
					t.Errorf("%s = %q, want %q", key, got, want)
				}
			}
		})
	}
}

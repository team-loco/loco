package service

import (
	"maps"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
)

const maxBuildsListed = 10

type buildEventRow struct {
	eventType   string
	producer    genDb.ProducerType
	producerID  *uuid.UUID
	reason      string
	message     string
	subjectID   uuid.UUID
	workspaceID *uuid.UUID
	orgID       *uuid.UUID
	resourceID  *uuid.UUID
	data        map[string]any
}

func (f *buildFixture) buildEvents(t *testing.T) []buildEventRow {
	t.Helper()
	rows, err := f.pool.Query(
		t.Context(),
		`SELECT type, producer_type, producer_id, reason, message, subject_id, workspace_id, org_id, resource_id, data
		 FROM events WHERE subject_type = $1 ORDER BY seq`,
		events.SubjectBuild,
	)
	if err != nil {
		t.Fatalf("list build events: %v", err)
	}
	defer rows.Close()
	var out []buildEventRow
	for rows.Next() {
		var row buildEventRow
		if scanErr := rows.Scan(
			&row.eventType,
			&row.producer,
			&row.producerID,
			&row.reason,
			&row.message,
			&row.subjectID,
			&row.workspaceID,
			&row.orgID,
			&row.resourceID,
			&row.data,
		); scanErr != nil {
			t.Fatalf("scan build event: %v", scanErr)
		}
		out = append(out, row)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		t.Fatalf("read build events: %v", rowsErr)
	}
	return out
}

// wantBuildOutcome checks the build's one outcome event: its kind, producer, message and data beside
// the build and resource IDs.
func (f *buildFixture) wantBuildOutcome(
	t *testing.T, id, kind string, producer genDb.ProducerType, message string, data map[string]any,
) {
	t.Helper()
	var outcomes []buildEventRow
	for _, row := range f.buildEvents(t) {
		if row.subjectID.String() == id &&
			(row.eventType == events.BuildSucceeded || row.eventType == events.BuildFailed) {
			outcomes = append(outcomes, row)
		}
	}
	if len(outcomes) != 1 || outcomes[0].eventType != kind {
		t.Fatalf("build %s outcomes = %v, want one %s event", id, outcomes, kind)
	}
	row := outcomes[0]
	resourceID := f.row(t, id).ResourceID
	if row.resourceID == nil || *row.resourceID != resourceID ||
		row.workspaceID == nil || *row.workspaceID != f.workspaceID(t) ||
		row.orgID == nil || row.orgID.String() != f.organizationID(t) {
		t.Fatalf("build %s outcome scope = %+v", id, row)
	}
	var wantCluster *uuid.UUID
	if producer == genDb.ProducerTypeBuilder {
		wantCluster = &f.clusterID
	}
	if row.producer != producer || !sameID(row.producerID, wantCluster) {
		t.Fatalf(
			"build %s outcome producer = %s/%v, want %s/%v",
			id,
			row.producer,
			row.producerID,
			producer,
			wantCluster,
		)
	}
	if row.message != message {
		t.Fatalf("build %s outcome message = %q, want %q", id, row.message, message)
	}
	resource, err := f.queries.GetResourceByID(t.Context(), resourceID)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{events.FieldBuildID: id, events.FieldResourceID: resourceID.String()}
	maps.Copy(want, data)
	wantReason := ""
	if kind == events.BuildFailed {
		wantReason = events.BuildFailureBuild
		want[events.FieldResourceName] = resource.Name
	}
	if row.reason != wantReason {
		t.Fatalf("build %s outcome reason = %q, want %q", id, row.reason, wantReason)
	}
	if !maps.Equal(row.data, want) {
		t.Fatalf("build %s outcome data = %v, want %v", id, row.data, want)
	}
}

func TestBuildMutationsRecordEvents(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	resource, err := f.queries.GetResourceByID(t.Context(), f.resourceID)
	if err != nil {
		t.Fatalf("get resource: %v", err)
	}

	created := f.create(t, 100)
	buildID := created.GetBuildId()
	f.uploadFor(t, buildID, 100)
	if _, startErr := f.start(buildID); startErr != nil {
		t.Fatalf("start build: %v", startErr)
	}
	if _, cancelErr := f.cancel(buildID); cancelErr != nil {
		t.Fatalf("cancel build: %v", cancelErr)
	}

	got := f.buildEvents(t)
	types := make([]string, len(got))
	for i, row := range got {
		types[i] = row.eventType
		if row.resourceID == nil || *row.resourceID != resource.ID {
			t.Fatalf("%s resource = %v, want %s", row.eventType, row.resourceID, resource.ID)
		}
		if row.subjectID.String() != buildID {
			t.Fatalf("%s subject = %s, want build %s", row.eventType, row.subjectID, buildID)
		}
		if row.workspaceID == nil || *row.workspaceID != resource.WorkspaceID || row.orgID == nil {
			t.Fatalf("%s scope = workspace %v org %v, want workspace %s and its org",
				row.eventType, row.workspaceID, row.orgID, resource.WorkspaceID)
		}
	}
	want := []string{events.BuildCreated, events.BuildStarted, events.BuildCanceled}
	if !slices.Equal(types, want) {
		t.Fatalf("build events = %v, want %v", types, want)
	}
}

func TestBuildMutationsFailWithoutTheirEvents(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	created := f.create(t, 100)
	buildID := created.GetBuildId()
	f.uploadFor(t, buildID, 100)
	if _, err := f.pool.Exec(t.Context(), failEventInsertsSQL); err != nil {
		t.Fatalf("install failing trigger: %v", err)
	}

	resourceID := f.resourceID.String()
	createReq := &buildv1.CreateBuildRequest{
		ResourceId:     resourceID,
		DockerfilePath: testDockerfile,
		SourceSize:     100,
	}
	if _, err := f.server.CreateBuild(f.ctx, createReq); err == nil {
		t.Fatal("create succeeded without its event")
	}
	builds, err := f.queries.ListBuildsForResource(t.Context(), genDb.ListBuildsForResourceParams{
		ResourceID: f.resourceID,
		Limit:      maxBuildsListed,
	})
	if err != nil || len(builds) != 1 {
		t.Fatalf("builds after failed create = %d (%v), want 1", len(builds), err)
	}

	if _, err := f.start(buildID); err == nil {
		t.Fatal("start succeeded without its event")
	}
	wantStatus(t, f.get(t, buildID), buildv1.BuildStatus_BUILD_STATUS_AWAITING_UPLOAD)

	if _, err := f.cancel(buildID); err == nil {
		t.Fatal("cancel succeeded without its event")
	}
	wantStatus(t, f.get(t, buildID), buildv1.BuildStatus_BUILD_STATUS_AWAITING_UPLOAD)
}

func TestTokenBuildFailureNamesTheBuilder(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	tokenID := f.apiToken(t)
	p, ok := reqctx.PrincipalFrom(f.ctx)
	if !ok {
		t.Fatal("fixture has no principal")
	}
	p.Entity = genDb.Entity{Type: genDb.EntityTypeResource, ID: f.resourceID}
	p.ActorType = genDb.DeploymentActorTypeApiToken
	p.ActorID = tokenID
	p.UserID = uuid.Nil
	p.Method = genDb.DeploymentMethodApiToken
	f.ctx = reqctx.WithPrincipal(f.ctx, p)

	id := f.queued(t)
	if row := f.row(t, id); row.CreatedBy != tokenID || row.ApiTokenID == nil || *row.ApiTokenID != tokenID {
		t.Fatalf("build created by %s with token %v, want %s with token %s",
			row.CreatedBy, row.ApiTokenID, tokenID, tokenID)
	}
	session, _ := f.dispatchSession()
	if err := session.handleBuildStatus(f.ctx, buildStatus(id, agentv1.BuildPhase_BUILD_PHASE_FAILED)); err != nil {
		t.Fatalf("failed: %v", err)
	}
	var failed []buildEventRow
	for _, row := range f.buildEvents(t) {
		if row.subjectID.String() == id && row.eventType == events.BuildFailed {
			failed = append(failed, row)
		}
	}
	if len(failed) != 1 {
		t.Fatalf("build.failed events = %v, want one", failed)
	}
	ev := failed[0]
	if ev.producer != genDb.ProducerTypeBuilder || !sameID(ev.producerID, &f.clusterID) {
		t.Fatalf("build.failed producer = %s/%v, want the builder on %s", ev.producer, ev.producerID, f.clusterID)
	}
	if ev.reason != events.BuildFailureBuild || len(ev.data) != 3 {
		t.Fatalf("build.failed reason %q, data %v, want the build's reason and no requester", ev.reason, ev.data)
	}
}

// sameID reports whether two optional IDs are both unset or equal.
func sameID(got, want *uuid.UUID) bool {
	if got == nil || want == nil {
		return got == want
	}
	return *got == *want
}

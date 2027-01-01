package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/team-loco/loco/api/audit"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
)

type scopedAuditFixture struct {
	*eventFixture
	workspaceID      uuid.UUID
	resourceID       uuid.UUID
	otherResourceID  uuid.UUID
	otherWorkspaceID uuid.UUID
	otherOrgID       uuid.UUID
}

const auditServiceName = "audit-service"

func newScopedAuditFixture(t *testing.T) *scopedAuditFixture {
	t.Helper()
	f := newEventFixture(t)
	principal, ok := reqctx.PrincipalFrom(f.owner)
	owner := principal.Entity
	if !ok {
		t.Fatal("owner identity missing")
	}
	orgID := uuid.MustParse(f.orgID)
	workspaces := make([]uuid.UUID, 0, 2)
	for _, name := range []string{"audit-primary", "audit-other"} {
		id, err := f.queries.CreateWorkspace(
			t.Context(),
			genDb.CreateWorkspaceParams{OrgID: orgID, Name: name, CreatedBy: owner.ID},
		)
		if err != nil {
			t.Fatal(err)
		}
		workspaces = append(workspaces, id)
	}
	resources := make([]uuid.UUID, 0, 2)
	for _, name := range []string{auditServiceName, "audit-sibling"} {
		id, err := f.queries.CreateResource(
			t.Context(),
			genDb.CreateResourceParams{
				CreatedBy:   owner.ID,
				WorkspaceID: workspaces[0],
				Slug:        name,
				Name:        name,
				Type:        genDb.ResourceTypeService,
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		resources = append(resources, id)
	}
	otherOrg, err := f.queries.CreateOrganization(
		t.Context(),
		genDb.CreateOrganizationParams{Name: "audit-foreign", CreatedBy: new(owner.ID)},
	)
	if err != nil {
		t.Fatal(err)
	}
	result := &scopedAuditFixture{f, workspaces[0], resources[0], resources[1], workspaces[1], otherOrg.ID}
	for _, resourceID := range resources {
		for _, kind := range []string{
			events.ResourceRecovered,
			events.DeploymentFailed,
			events.DeploymentCanceled,
			events.BuildCanceled,
			events.DeploymentReady,
		} {
			subject := events.SubjectResource
			subjectID := resourceID
			if kind == events.DeploymentFailed {
				subject = events.SubjectDeployment
				subjectID = uuid.New()
			}
			if kind == events.DeploymentCanceled {
				subject = events.SubjectDeployment
				subjectID = uuid.New()
			}
			if kind == events.BuildCanceled {
				subject = events.SubjectBuild
				subjectID = uuid.New()
			}
			ev := events.Observation{
				Type:        kind,
				ResourceID:  new(resourceID),
				SubjectType: subject,
				SubjectID:   &subjectID,
			}
			if err := events.Observe(f.owner, f.queries, ev); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, workspaceID := range workspaces {
		ev := events.Observation{
			Type:        events.ResourceDeleted,
			WorkspaceID: new(workspaceID),
			SubjectType: events.SubjectWorkspace,
			SubjectID:   new(workspaceID),
		}
		if err := events.Observe(f.owner, f.queries, ev); err != nil {
			t.Fatal(err)
		}
	}
	return result
}

func scopedPrincipal(t *testing.T, entityType genDb.EntityType, entityID uuid.UUID, scope genDb.Scope) context.Context {
	t.Helper()
	scopes := []genDb.EntityScope{{EntityType: entityType, EntityID: entityID, Scope: scope}}
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{Scopes: scopes})
	if entityType == genDb.EntityTypeSystem {
		return elevate(ctx)
	}
	return ctx
}

func TestListEventsUsesNarrowestScopeAndParents(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	orgID := uuid.MustParse(f.orgID)
	for _, tc := range []struct {
		name        string
		entityType  genDb.EntityType
		entityID    uuid.UUID
		scope       genDb.Scope
		workspaceID string
		resourceID  string
		code        connect.Code
		count       int
	}{
		{"organization admin", genDb.EntityTypeOrganization, orgID, genDb.ScopeAdmin, "", "", 0, 12},
		{
			"organization reader denied",
			genDb.EntityTypeOrganization,
			orgID,
			genDb.ScopeRead,
			"",
			"",
			connect.CodePermissionDenied,
			0,
		},
		{"workspace admin", genDb.EntityTypeWorkspace, f.workspaceID, genDb.ScopeAdmin, f.workspaceID.String(), "", 0, 11},
		{
			"workspace reader denied",
			genDb.EntityTypeWorkspace,
			f.workspaceID,
			genDb.ScopeRead,
			f.workspaceID.String(),
			"",
			connect.CodePermissionDenied,
			0,
		},
		{"resource reader", genDb.EntityTypeResource, f.resourceID, genDb.ScopeRead, "", f.resourceID.String(), 0, 5},
		{
			"resource admin",
			genDb.EntityTypeResource,
			f.resourceID,
			genDb.ScopeAdmin,
			f.workspaceID.String(),
			f.resourceID.String(),
			0,
			5,
		},
		{
			"resource does not grant workspace",
			genDb.EntityTypeResource,
			f.resourceID,
			genDb.ScopeRead,
			f.workspaceID.String(),
			"",
			connect.CodePermissionDenied,
			0,
		},
		{
			"resource does not grant organization",
			genDb.EntityTypeResource,
			f.resourceID,
			genDb.ScopeRead,
			"",
			"",
			connect.CodePermissionDenied,
			0,
		},
		{
			"workspace parent mismatch",
			genDb.EntityTypeResource,
			f.resourceID,
			genDb.ScopeRead,
			f.otherWorkspaceID.String(),
			f.resourceID.String(),
			connect.CodeNotFound,
			0,
		},
		{
			"sibling resource denied",
			genDb.EntityTypeResource,
			f.resourceID,
			genDb.ScopeRead,
			"",
			f.otherResourceID.String(),
			connect.CodePermissionDenied,
			0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := &eventv1.ListEventsRequest{OrgId: f.orgID, WorkspaceId: tc.workspaceID, ResourceId: tc.resourceID}
			resp, err := f.events.ListEvents(scopedPrincipal(t, tc.entityType, tc.entityID, tc.scope), req)
			if tc.code != 0 {
				if codeOf(err) != tc.code {
					t.Fatalf("error=%v, want %s", err, tc.code)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(resp.GetEvents()) != tc.count {
				t.Fatalf("events=%d, want %d", len(resp.GetEvents()), tc.count)
			}
			for _, ev := range resp.GetEvents() {
				if tc.resourceID != "" && ev.GetResourceId() != tc.resourceID {
					t.Fatalf("resource event escaped scope: %v", ev)
				}
				if tc.workspaceID != "" && ev.GetWorkspaceId() != tc.workspaceID {
					t.Fatalf("workspace event escaped scope: %v", ev)
				}
			}
		})
	}
	request := &eventv1.ListEventsRequest{OrgId: f.otherOrgID.String(), ResourceId: f.resourceID.String()}
	if _, err := f.events.ListEvents(
		scopedPrincipal(t, genDb.EntityTypeResource, f.resourceID, genDb.ScopeRead),
		request,
	); codeOf(
		err,
	) != connect.CodeNotFound {
		t.Fatalf("organization mismatch=%v", err)
	}
	missing := uuid.New()
	request = &eventv1.ListEventsRequest{OrgId: f.orgID, ResourceId: missing.String()}
	if _, err := f.events.ListEvents(
		scopedPrincipal(t, genDb.EntityTypeResource, f.resourceID, genDb.ScopeRead),
		request,
	); codeOf(
		err,
	) != connect.CodePermissionDenied {
		t.Fatalf("missing unauthorized resource=%v", err)
	}
	if _, err := f.events.ListEvents(t.Context(), request); codeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("anonymous=%v", err)
	}
}

func TestListEventsChecksWorkspaceAuthorizationBeforeParents(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	ctx := scopedPrincipal(t, genDb.EntityTypeWorkspace, f.workspaceID, genDb.ScopeAdmin)
	wrongOrg := &eventv1.ListEventsRequest{OrgId: f.otherOrgID.String(), WorkspaceId: f.workspaceID.String()}
	if _, err := f.events.ListEvents(ctx, wrongOrg); codeOf(err) != connect.CodeNotFound {
		t.Fatalf("workspace organization mismatch=%v", err)
	}
	missing := uuid.New()
	for _, id := range []uuid.UUID{f.otherWorkspaceID, missing} {
		_, err := f.events.ListEvents(ctx, &eventv1.ListEventsRequest{OrgId: f.orgID, WorkspaceId: id.String()})
		if codeOf(err) != connect.CodePermissionDenied {
			t.Fatalf("unauthorized workspace=%v", err)
		}
	}
	_, err := f.events.ListEvents(scopedPrincipal(t, genDb.EntityTypeWorkspace, missing, genDb.ScopeAdmin),
		&eventv1.ListEventsRequest{OrgId: f.orgID, WorkspaceId: missing.String()})
	if codeOf(err) != connect.CodeNotFound {
		t.Fatalf("authorized missing workspace=%v", err)
	}
	_, err = f.events.ListEvents(scopedPrincipal(t, genDb.EntityTypeResource, missing, genDb.ScopeRead),
		&eventv1.ListEventsRequest{OrgId: f.orgID, ResourceId: missing.String()})
	if codeOf(err) != connect.CodeNotFound {
		t.Fatalf("authorized missing resource=%v", err)
	}
}

func TestListEventsPagesMatchingHistoryAndRetainsDeletedResource(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	ctx := scopedPrincipal(t, genDb.EntityTypeResource, f.resourceID, genDb.ScopeRead)
	request := &eventv1.ListEventsRequest{OrgId: f.orgID, ResourceId: f.resourceID.String(), PageSize: 2,
		Filter: &eventv1.EventFilter{Types: []string{
			events.DeploymentCanceled, events.DeploymentFailed, events.BuildCanceled, events.DeploymentReady,
		}}}
	var seqs []int64
	var kinds []string
	for {
		response, err := f.events.ListEvents(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range response.GetEvents() {
			if ev.GetResourceId() != f.resourceID.String() ||
				ev.GetProducer().GetType() != string(genDb.ProducerTypeApi) {
				t.Fatalf("event=%v", ev)
			}
			if len(seqs) > 0 && ev.GetSeq() >= seqs[len(seqs)-1] {
				t.Fatal("sequence is not strictly decreasing")
			}
			seqs = append(seqs, ev.GetSeq())
			kinds = append(kinds, ev.GetType())
		}
		if response.GetNextPageToken() == "" {
			break
		}
		if request.GetPageToken() != "" {
			t.Fatal("exact final page should have no cursor")
		}
		request.PageToken = response.GetNextPageToken()
		if err := events.Observe(
			f.owner,
			f.queries,
			events.Observation{
				Type:        events.DeploymentReady,
				ResourceID:  new(f.resourceID),
				SubjectType: events.SubjectResource,
				SubjectID:   new(f.resourceID),
			},
		); err != nil {
			t.Fatal(err)
		}
	}
	expected := []string{
		events.DeploymentReady,
		events.BuildCanceled,
		events.DeploymentCanceled,
		events.DeploymentFailed,
	}
	if !slices.Equal(kinds, expected) {
		t.Fatalf("types=%v, want %v", kinds, expected)
	}
	deleted, err := f.pool.Exec(t.Context(), "DELETE FROM resources WHERE id=$1", f.resourceID)
	if err != nil || deleted.RowsAffected() != 1 {
		t.Fatalf("delete=%v %v", deleted, err)
	}
	request.ResourceId = ""
	request.WorkspaceId = f.workspaceID.String()
	request.PageToken = ""
	request.PageSize = 100
	response, err := f.events.ListEvents(
		scopedPrincipal(t, genDb.EntityTypeWorkspace, f.workspaceID, genDb.ScopeAdmin),
		request,
	)
	if err != nil {
		t.Fatal(err)
	}
	retained := 0
	for _, ev := range response.GetEvents() {
		if ev.GetResourceId() == f.resourceID.String() {
			retained++
		}
	}
	if retained != 5 {
		t.Fatalf("retained matching events=%d, want5", retained)
	}
	request.ResourceId = f.resourceID.String()
	if _, err := f.events.ListEvents(ctx, request); codeOf(err) != connect.CodeNotFound {
		t.Fatalf("deleted resource=%v", err)
	}
}

func TestDeploymentAndScaleEventsStayInTheirEnvironment(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	stagingID := f.deployToProductionAndStaging(t)
	for _, environmentID := range []uuid.UUID{f.envID, stagingID} {
		f.finishRollouts(t)
		if err := scaleResourceIn(t, f, environmentID, 3); err != nil {
			t.Fatal(err)
		}
	}
	for _, environmentID := range []uuid.UUID{f.envID, stagingID} {
		wantEnvironmentEvent(t, f, f.resourceID, environmentID, events.DeploymentCreated)
		wantEnvironmentRecord(t, f, f.resourceID, environmentID, audit.ResourceScaled)
	}
}

func TestApplyDeploymentEventsStayInTheirEnvironment(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.prepareApply(t)
	stagingID := f.prepareStaging(t)
	file := planFileHeader + applyFileWorkerOverride
	for _, environmentID := range []uuid.UUID{f.envID, stagingID} {
		applyOK(t, f, file, applyOptions{environmentID: environmentID})
	}
	resource, found := f.resourceByName(t, applyWorker)
	if !found {
		t.Fatal("worker resource missing")
	}
	for _, environmentID := range []uuid.UUID{f.envID, stagingID} {
		wantEnvironmentEvent(t, f, resource.ID, environmentID, events.DeploymentCreated)
	}
}

func wantEnvironmentEvent(
	t *testing.T,
	f *deployFixture,
	resourceID, environmentID uuid.UUID,
	kind string,
) *eventv1.Event {
	t.Helper()
	server := NewEventServer(f.pool, f.queries)
	owner, err := f.queries.GetWorkspaceOrganizationIDByResourceID(t.Context(), resourceID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := scopedPrincipal(t, genDb.EntityTypeResource, resourceID, genDb.ScopeRead)
	response, err := server.ListEvents(ctx, &eventv1.ListEventsRequest{
		OrgId: owner.OrgID.String(), ResourceId: resourceID.String(), EnvironmentId: environmentID.String(),
		Types: []string{kind},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.GetEvents()) == 0 {
		t.Fatalf("no %s events in %s", kind, environmentID)
	}
	for _, event := range response.GetEvents() {
		if event.GetEnvironmentId() != environmentID.String() {
			t.Fatalf("event environment = %s, want %s", event.GetEnvironmentId(), environmentID)
		}
	}
	return response.GetEvents()[0]
}

// wantEnvironmentRecord returns the one audit record of the action on the resource in the environment.
func wantEnvironmentRecord(
	t *testing.T,
	f *deployFixture,
	resourceID, environmentID uuid.UUID,
	action string,
) *auditv1.AuditRecord {
	t.Helper()
	owner, err := f.queries.GetWorkspaceOrganizationIDByResourceID(t.Context(), resourceID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := scopedPrincipal(t, genDb.EntityTypeOrganization, owner.OrgID, genDb.ScopeAdmin)
	response, err := NewAuditServer(f.pool, f.queries).ListAudit(ctx, &auditv1.ListAuditRequest{
		OrgId: owner.OrgID.String(), ResourceId: resourceID.String(), EnvironmentId: environmentID.String(),
		Actions: []string{action},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.GetRecords()) != 1 {
		t.Fatalf("%s records in %s = %v, want one", action, environmentID, response.GetRecords())
	}
	return response.GetRecords()[0]
}

type eventPrincipalInjector struct{ principal reqctx.Principal }

func (i eventPrincipalInjector) Interceptor(next connect.ServerFunc) connect.ServerFunc {
	return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
		return next(streamTestContext(ctx, i.principal), spec, stream)
	}
}

func TestEnvironmentLifecycleEventsStayInTheirEnvironment(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	server := NewEnvironmentServer(f.pool, f.queries, testKeys("k1"), limits.Defaults(), nil, nil)
	created, err := server.CreateEnvironment(f.owner, &environmentv1.CreateEnvironmentRequest{
		WorkspaceId: f.workspaceID.String(),
		Name:        "review",
	})
	if err != nil {
		t.Fatal(err)
	}
	environmentID := created.GetEnvironmentId()
	want := func(kind string) {
		t.Helper()
		response, listErr := NewAuditServer(f.pool, f.queries).ListAudit(f.owner, &auditv1.ListAuditRequest{
			OrgId: f.orgID, WorkspaceId: f.workspaceID.String(), EnvironmentId: environmentID, Actions: []string{kind},
		})
		if listErr != nil {
			t.Fatal(listErr)
		}
		if len(response.GetRecords()) != 1 {
			t.Fatalf("%s records = %v, want one", kind, response.GetRecords())
		}
		record := response.GetRecords()[0]
		if record.GetEnvironmentId() != environmentID || record.GetTarget().GetId() != environmentID {
			t.Fatalf("%s record = %v", kind, record)
		}
	}
	want(audit.EnvironmentCreated)
	if _, err = server.UpdateEnvironment(f.owner, &environmentv1.UpdateEnvironmentRequest{
		EnvironmentId: environmentID, Name: new("Renamed"),
	}); err != nil {
		t.Fatal(err)
	}
	want(audit.EnvironmentUpdated)
	if _, err = server.DeleteEnvironment(
		f.owner,
		&environmentv1.DeleteEnvironmentRequest{EnvironmentId: environmentID},
	); err != nil {
		t.Fatal(err)
	}
	want(audit.EnvironmentDeleted)
}

func TestListEventsFiltersByResourceName(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	for _, tc := range []struct {
		resources []string
		want      int
	}{
		{[]string{auditServiceName}, 1},
		{[]string{auditServiceName, "audit-sibling"}, 2},
		{[]string{"audit-other"}, 0},
	} {
		res, err := f.events.ListEvents(f.owner, &eventv1.ListEventsRequest{
			OrgId: f.orgID,
			Filter: &eventv1.EventFilter{
				Types: []string{events.DeploymentFailed}, Resources: tc.resources,
			},
		})
		if err != nil {
			t.Fatalf("ListEvents(%v): %v", tc.resources, err)
		}
		if got := len(res.GetEvents()); got != tc.want {
			t.Errorf("ListEvents(%v) found %d events, want %d", tc.resources, got, tc.want)
		}
	}
}

func TestListEventsReadableResourcesOfAWorkspace(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	for _, tc := range []struct {
		name       string
		entityType genDb.EntityType
		entityID   uuid.UUID
		readable   bool
		requested  []uuid.UUID
		code       connect.Code
		resources  []uuid.UUID
	}{
		{"resource reader without the flag", genDb.EntityTypeResource, f.resourceID, false, nil,
			connect.CodePermissionDenied, nil},
		{"resource reader", genDb.EntityTypeResource, f.resourceID, true, nil, 0, []uuid.UUID{f.resourceID}},
		{"workspace reader", genDb.EntityTypeWorkspace, f.workspaceID, true, nil, 0,
			[]uuid.UUID{f.resourceID, f.otherResourceID}},
		{"reader of another workspace", genDb.EntityTypeWorkspace, f.otherWorkspaceID, true, nil,
			connect.CodePermissionDenied, nil},
		{"workspace reader naming one resource", genDb.EntityTypeWorkspace, f.workspaceID, true,
			[]uuid.UUID{f.otherResourceID}, 0, []uuid.UUID{f.otherResourceID}},
		{"resource reader naming both resources", genDb.EntityTypeResource, f.resourceID, true,
			[]uuid.UUID{f.resourceID, f.otherResourceID}, 0, []uuid.UUID{f.resourceID}},
		{"resource reader naming the other resource", genDb.EntityTypeResource, f.resourceID, true,
			[]uuid.UUID{f.otherResourceID}, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := scopedPrincipal(t, tc.entityType, tc.entityID, genDb.ScopeRead)
			req := &eventv1.ListEventsRequest{
				OrgId: f.orgID, WorkspaceId: f.workspaceID.String(), ReadableResources: tc.readable,
			}
			for _, id := range tc.requested {
				req.ResourceIds = append(req.ResourceIds, id.String())
			}
			got, err := f.events.ListEvents(ctx, req)
			if tc.code != 0 {
				if codeOf(err) != tc.code {
					t.Fatalf("err = %v, want %v", err, tc.code)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			seen := map[uuid.UUID]int{}
			for _, e := range got.GetEvents() {
				seen[uuid.MustParse(e.GetResourceId())]++
			}
			if len(seen) != len(tc.resources) {
				t.Fatalf("resources = %v, want %v", seen, tc.resources)
			}
			for _, id := range tc.resources {
				if seen[id] != 5 {
					t.Fatalf("resource %s has %d events, want 5: %v", id, seen[id], seen)
				}
			}
		})
	}
}

func TestListEventsReadableResourcesOfAnAdminGrant(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	ctx := scopedPrincipal(t, genDb.EntityTypeResource, f.resourceID, genDb.ScopeAdmin)
	got, err := f.events.ListEvents(ctx, &eventv1.ListEventsRequest{
		OrgId: f.orgID, WorkspaceId: f.workspaceID.String(), ReadableResources: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.GetEvents()) == 0 {
		t.Fatal("no events for the granted resource")
	}
	for _, e := range got.GetEvents() {
		if e.GetResourceId() != f.resourceID.String() {
			t.Fatalf("event of resource %s, want only %s", e.GetResourceId(), f.resourceID)
		}
	}
}

// failingOwnerLookup fails the nth lookup of a workspace's organization.
type failingOwnerLookup struct {
	genDb.Querier
	failOn int
	calls  int
}

var errOwnerLookup = errors.New("connection reset")

func (q *failingOwnerLookup) GetOrganizationIDByWorkspaceID(ctx context.Context, id uuid.UUID) (uuid.UUID, error) {
	q.calls++
	if q.calls == q.failOn {
		return uuid.Nil, errOwnerLookup
	}
	return q.Querier.GetOrganizationIDByWorkspaceID(ctx, id)
}

func TestListEventsFailsWhenAnAccessCheckFails(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{Scopes: []genDb.EntityScope{
		{EntityType: genDb.EntityTypeOrganization, EntityID: uuid.MustParse(f.orgID), Scope: genDb.ScopeRead},
		{EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeRead},
	}})
	for name, failOn := range map[string]int{"workspace events": 1, "workspace resources": 2} {
		t.Run(name, func(t *testing.T) {
			server := NewEventServer(f.pool, &failingOwnerLookup{Querier: f.queries, failOn: failOn})
			got, err := server.ListEvents(ctx, &eventv1.ListEventsRequest{
				OrgId: f.orgID, WorkspaceId: f.workspaceID.String(), ReadableResources: true,
			})
			if !errors.Is(err, errOwnerLookup) || accessDenied(err) {
				t.Fatalf("got %d events, err = %v, want the failed check", len(got.GetEvents()), err)
			}
		})
	}
}

func TestOrganizationHistoryFailsWhenTheOperatorReachIsNotRecorded(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	errRecorder := errors.New("connection reset")
	operator := scopedPrincipal(t, genDb.EntityTypeSystem, uuid.Nil, genDb.ScopeAdmin)
	failing := reqctx.WithReachRecorder(operator, func(context.Context, uuid.UUID) error { return errRecorder })
	for name, read := range map[string]func(context.Context) error{
		"events": func(ctx context.Context) error {
			_, err := f.events.ListEvents(ctx, &eventv1.ListEventsRequest{OrgId: f.orgID})
			return err
		},
		"audit": func(ctx context.Context) error {
			_, err := f.audit.ListAudit(ctx, &auditv1.ListAuditRequest{OrgId: f.orgID})
			return err
		},
	} {
		if err := read(failing); !errors.Is(err, errRecorder) {
			t.Errorf("%s while the recorder fails: err = %v, want %v", name, err, errRecorder)
		}
		if err := read(operator); err != nil {
			t.Errorf("%s with an elevation: %v", name, err)
		}
		withoutElevation := reqctx.WithPrincipal(t.Context(), reqctx.Principal{Scopes: []genDb.EntityScope{
			{EntityType: genDb.EntityTypeSystem, Scope: genDb.ScopeAdmin},
		}})
		if err := read(withoutElevation); err != nil {
			t.Errorf("%s without an elevation: %v", name, err)
		}
	}
}

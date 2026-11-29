package service

import (
	"slices"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
)

func TestListEventsRequestIDAndProducers(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	orgID := uuid.MustParse(f.orgID)
	cluster, other := uuid.New(), uuid.New()
	var primary []int64
	requestIDs := []string{uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()}
	for _, workspace := range []uuid.UUID{f.workspaceID, f.otherWorkspaceID} {
		producers := []events.Producer{
			{Type: genDb.ProducerTypeApi}, {Type: genDb.ProducerTypeAgent, ID: &cluster},
			{Type: genDb.ProducerTypeScheduler}, {Type: genDb.ProducerTypeAgent, ID: &other},
			{Type: genDb.ProducerTypeApi},
		}
		for i, producer := range producers {
			seq, err := f.queries.InsertEvent(t.Context(), genDb.InsertEventParams{
				Type:         events.BuildFailed,
				OrgID:        &orgID,
				WorkspaceID:  &workspace,
				ResourceID:   &f.resourceID,
				ProducerType: producer.Type,
				ProducerID:   producer.ID,
				RequestID:    new(requestIDs[i]),
				Data:         []byte(`{}`),
			})
			if err != nil {
				t.Fatal(err)
			}
			if workspace == f.workspaceID {
				primary = append(primary, seq)
			}
		}
	}
	api := "@producer:" + string(genDb.ProducerTypeApi)
	for _, tc := range []struct {
		name  string
		query string
		want  []int64
	}{
		{name: "the API", query: api, want: []int64{primary[4], primary[0]}},
		{name: "one cluster's agent", query: "@producer:" + cluster.String(), want: []int64{primary[1]}},
		{name: "every agent", query: "@producer:agent", want: []int64{primary[3], primary[1]}},
		{name: "scheduler", query: "@producer:scheduler", want: []int64{primary[2]}},
		{name: "API and scheduler", query: "(" + api + " OR @producer:scheduler)",
			want: []int64{primary[4], primary[2], primary[0]}},
		{name: "request ID", query: "@request:" + requestIDs[1], want: []int64{primary[1]}},
		{name: "request ID as text", query: requestIDs[1], want: []int64{primary[1]}},
		{name: "combined", query: "@producer:" + cluster.String() + " @request:" + requestIDs[1], want: []int64{primary[1]}},
		{name: "different request", query: "@request:" + uuid.NewString()},
		{name: "different producer", query: "@producer:" + uuid.NewString()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, resource := range []string{"", f.resourceID.String()} {
				req := &eventv1.ListEventsRequest{
					OrgId:       f.orgID,
					WorkspaceId: f.workspaceID.String(),
					ResourceId:  resource,
					Query:       "@type:" + events.BuildFailed + " " + tc.query,
					PageSize:    1,
				}
				var got []int64
				for {
					res, err := f.events.ListEvents(f.owner, req)
					if err != nil {
						t.Fatal(err)
					}
					for _, e := range res.GetEvents() {
						got = append(got, e.GetSeq())
					}
					if res.GetNextPageToken() == "" {
						break
					}
					req.PageToken = res.GetNextPageToken()
				}
				if !slices.Equal(got, tc.want) {
					t.Fatalf("resource=%s: seqs=%v want %v", resource, got, tc.want)
				}
			}
		})
	}
	req := &eventv1.ListEventsRequest{
		OrgId: f.orgID,
		Query: "@type:" + events.BuildFailed + " @request:" + requestIDs[0] + " " + api,
	}
	orgResult, err := f.events.ListEvents(f.owner, req)
	if err != nil || len(orgResult.GetEvents()) != 2 {
		t.Fatalf("org search=%v %v", orgResult, err)
	}
	admin := scopedPrincipal(t, genDb.EntityTypeWorkspace, f.workspaceID, genDb.ScopeAdmin)
	for _, workspace := range []string{"", f.otherWorkspaceID.String()} {
		req.WorkspaceId = workspace
		if _, scopeErr := f.events.ListEvents(admin, req); codeOf(scopeErr) != connect.CodePermissionDenied {
			t.Fatalf("widened scope: %v", scopeErr)
		}
	}
	req.WorkspaceId = f.workspaceID.String()
	scoped, err := f.events.ListEvents(admin, req)
	if err != nil || len(scoped.GetEvents()) != 1 {
		t.Fatalf("workspace search=%v %v", scoped, err)
	}
}

func TestEventRequestIDTimeBoundsAtEveryScope(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	orgID := uuid.MustParse(f.orgID)
	requestID := uuid.NewString()
	ctx := reqctx.WithRequest(f.owner, reqctx.Request{ID: requestID})
	if err := events.Observe(ctx, f.queries, events.Observation{
		Type: events.BuildFailed, ResourceID: &f.resourceID,
	}); err != nil {
		t.Fatal(err)
	}
	scopes := []genDb.EntityType{
		genDb.EntityTypeOrganization, genDb.EntityTypeWorkspace, genDb.EntityTypeResource,
	}
	for _, scope := range scopes {
		req := &eventv1.ListEventsRequest{OrgId: orgID.String(), Query: "@request:" + requestID +
			" @producer:api @type:" + events.BuildFailed}
		if scope != genDb.EntityTypeOrganization {
			req.WorkspaceId = f.workspaceID.String()
		}
		if scope == genDb.EntityTypeResource {
			req.ResourceId = f.resourceID.String()
		}
		res, err := f.events.ListEvents(f.owner, req)
		if err != nil || len(res.GetEvents()) != 1 {
			t.Fatalf("initial: %v %v", res, err)
		}
		at := res.GetEvents()[0].GetOccurredAt()
		req.StartTime = at
		included, err := f.events.ListEvents(f.owner, req)
		if err != nil || len(included.GetEvents()) != 1 {
			t.Fatalf("%s inclusive start: %v %v", scope, included, err)
		}
		req.StartTime = nil
		req.EndTime = at
		excluded, err := f.events.ListEvents(f.owner, req)
		if err != nil || len(excluded.GetEvents()) != 0 {
			t.Fatalf("%s exclusive end: %v %v", scope, excluded, err)
		}
	}
}

package service

import (
	"slices"
	"testing"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
)

const labelScheduler = "scheduler"

func TestListEventsProducerFilterAtEveryScope(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	orgID := uuid.MustParse(f.orgID)
	cluster, other := uuid.New(), uuid.New()
	var primary []int64
	for _, workspace := range []uuid.UUID{f.workspaceID, f.otherWorkspaceID} {
		producers := []events.Producer{
			{Type: genDb.ProducerTypeApi}, {Type: genDb.ProducerTypeAgent, ID: &cluster},
			{Type: genDb.ProducerTypeScheduler}, {Type: genDb.ProducerTypeAgent, ID: &other},
			{Type: genDb.ProducerTypeApi},
		}
		for _, producer := range producers {
			seq, err := f.queries.InsertEvent(t.Context(), genDb.InsertEventParams{
				Type:         events.BuildFailed,
				OrgID:        &orgID,
				WorkspaceID:  &workspace,
				ResourceID:   &f.resourceID,
				ProducerType: producer.Type,
				ProducerID:   producer.ID,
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
	for _, tc := range []struct {
		name      string
		producers []string
		want      []int64
	}{
		{name: "the API", producers: []string{labelAPI}, want: []int64{primary[4], primary[0]}},
		{name: "every agent", producers: []string{string(genDb.ProducerTypeAgent)}, want: []int64{primary[3], primary[1]}},
		{name: "scheduler", producers: []string{labelScheduler}, want: []int64{primary[2]}},
		{name: "API and scheduler", producers: []string{labelAPI, labelScheduler},
			want: []int64{primary[4], primary[2], primary[0]}},
		{name: "no builder", producers: []string{"builder"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, resource := range []string{"", f.resourceID.String()} {
				req := &eventv1.ListEventsRequest{
					OrgId:       f.orgID,
					WorkspaceId: f.workspaceID.String(),
					ResourceId:  resource,
					Filter:      &eventv1.EventFilter{Types: []string{events.BuildFailed}, Producers: tc.producers},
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
		OrgId:  f.orgID,
		Filter: &eventv1.EventFilter{Types: []string{events.BuildFailed}, Producers: []string{labelAPI}},
	}
	orgResult, err := f.events.ListEvents(f.owner, req)
	if err != nil || len(orgResult.GetEvents()) != 4 {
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
	if err != nil || len(scoped.GetEvents()) != 2 {
		t.Fatalf("workspace search=%v %v", scoped, err)
	}
}

func TestEventTimeBoundsAtEveryScope(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	orgID := uuid.MustParse(f.orgID)
	if err := events.Observe(f.owner, f.queries, events.Observation{
		Type: events.BuildFailed, ResourceID: &f.resourceID,
	}); err != nil {
		t.Fatal(err)
	}
	scopes := []genDb.EntityType{
		genDb.EntityTypeOrganization, genDb.EntityTypeWorkspace, genDb.EntityTypeResource,
	}
	for _, scope := range scopes {
		req := &eventv1.ListEventsRequest{
			OrgId:  orgID.String(),
			Filter: &eventv1.EventFilter{Types: []string{events.BuildFailed}, Producers: []string{labelAPI}},
		}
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

func TestClusterEventHistoryRequiresSystemRead(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	cluster := uuid.New()
	req := &adminv1.ListEventsRequest{
		OrgId:     f.orgID,
		ClusterId: cluster.String(),
		Filter:    &eventv1.EventFilter{Query: "registry"},
	}
	if _, err := NewEventAdminServer(
		f.pool,
		f.queries,
	).ListEvents(f.owner, req); codeOf(
		err,
	) != connect.CodePermissionDenied {
		t.Fatalf("organization owner read cluster events: %v", err)
	}
	req.OrgId = ""
	if _, err := NewEventAdminServer(f.pool, f.queries).ListEvents(systemAdminContext(t), req); err != nil {
		t.Fatalf("system admin read: %v", err)
	}
}

func TestClusterEventHistoryKeepsDeploymentReportsInTheirCluster(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	deployment, err := f.deploy(t.Context(), staticSpec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.pool.Exec(t.Context(), `INSERT INTO placements
 (resource_id,environment_id,cluster_id,region,deployment_id,desired_deleted)
 VALUES ($1,$2,$3,'us-ca-1',$4,true)`, f.resourceID, f.envID, f.otherCluster, deployment); err != nil {
		t.Fatal(err)
	}
	for _, cluster := range []uuid.UUID{f.clusterID, f.otherCluster} {
		if _, err = f.queries.InsertEvent(t.Context(), genDb.InsertEventParams{
			Type:         events.ResourceDegraded,
			ResourceID:   &f.resourceID,
			DeploymentID: &deployment,
			ProducerType: genDb.ProducerTypeAgent,
			ProducerID:   &cluster,
			Data:         []byte(`{}`),
			Message:      cluster.String(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, cluster := range []uuid.UUID{f.clusterID, f.otherCluster} {
		entries, readErr := events.List(t.Context(), f.pool, events.Query{
			ClusterID: &cluster,
			Limit:     100,
			Filter:    events.Filter{Types: []string{events.ResourceDegraded}, Query: planSvc},
		})
		if readErr != nil {
			t.Fatal(readErr)
		}
		preview, previewErr := f.queries.ListClusterEvents(t.Context(), &cluster)
		if previewErr != nil {
			t.Fatal(previewErr)
		}
		for _, row := range preview {
			if row.Event.Type == events.ResourceDegraded && row.Event.Message != cluster.String() {
				t.Fatalf("preview leaked another cluster: %v", row)
			}
		}
		if len(entries) != 1 || entries[0].Message != cluster.String() {
			t.Fatalf("cluster %s got reports %v", cluster, entries)
		}
	}
}

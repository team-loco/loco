package events_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
)

func TestListedAndStreamedEventsNameTheirResource(t *testing.T) {
	pool := dbtest.NewPool(t)
	q := genDb.New(pool)
	var live, gone, orgID uuid.UUID
	if err := pool.QueryRow(t.Context(), `
 WITH u AS (INSERT INTO users(email) VALUES ('names@example.test') RETURNING id),
 o AS (INSERT INTO organizations(name,created_by) SELECT 'names',id FROM u RETURNING id),
 w AS (INSERT INTO workspaces(org_id,name,created_by) SELECT o.id,'names',u.id FROM o,u RETURNING id,org_id),
 r AS (INSERT INTO resources(workspace_id,slug,name,type,description,created_by)
 SELECT w.id,s.slug,s.name,'service','',u.id FROM w,u,(VALUES ('api','API server'),('old','Old')) s(slug,name)
 RETURNING id,slug)
 SELECT (SELECT id FROM r WHERE slug='api'),(SELECT id FROM r WHERE slug='old'),w.org_id FROM w`).
		Scan(&live, &gone, &orgID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uuid.UUID{live, gone} {
		if err := events.Observe(t.Context(), q, events.Observation{
			Type: events.ResourceDegraded, SubjectType: events.SubjectResource, SubjectID: &id,
		}); err != nil {
			t.Fatal(err)
		}
	}
	silent := events.Observation{Type: events.ClusterSilent, OrgID: &orgID}
	if err := events.Observe(t.Context(), q, silent); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), "DELETE FROM resources WHERE id=$1", gone); err != nil {
		t.Fatal(err)
	}
	rename := "UPDATE resources SET name='Gateway', slug='gateway' WHERE id=$1"
	if _, err := pool.Exec(t.Context(), rename, live); err != nil {
		t.Fatal(err)
	}
	if err := events.Publish(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	want := map[string][2]string{live.String(): {"Gateway", "gateway"}, gone.String(): {"", ""}, "": {"", ""}}
	for _, stream := range []bool{false, true} {
		rows, err := events.List(t.Context(), pool, events.Query{OrgID: orgID, Stream: stream, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != len(want) {
			t.Fatalf("stream=%t: %d events, want %d", stream, len(rows), len(want))
		}
		for _, row := range rows {
			id := ""
			if row.ResourceID != nil {
				id = row.ResourceID.String()
			}
			if got := [2]string{row.ResourceName, row.ResourceSlug}; got != want[id] {
				t.Errorf("stream=%t: resource %q named %q, want %q", stream, id, got, want[id])
			}
		}
	}
}

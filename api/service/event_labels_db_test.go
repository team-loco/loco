package service

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
)

const (
	labelRegion    = "us-va-1"
	labelError     = "error"
	labelAPI       = "api"
	labelRegionKey = "region"
)

func TestListEventsLabelsFiltersAndFacets(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	orgID := uuid.MustParse(f.orgID)
	for _, e := range []events.Observation{
		{Type: events.ResourceDegraded, Reason: "out_of_memory", Data: map[string]any{labelRegionKey: labelRegion}},
		{Type: events.DeploymentFailed, Data: map[string]any{"regions": []any{"us-ca-1", labelRegion}}},
		{Type: events.ResourceRecovered, Data: map[string]any{"replicas": "3"}},
	} {
		e.OrgID = &orgID
		if err := events.Observe(f.owner, f.queries, e); err != nil {
			t.Fatal(err)
		}
	}
	runtime := []string{events.ResourceDegraded, events.DeploymentFailed, events.ResourceRecovered}
	list := func(t *testing.T, filter *eventv1.EventFilter) []string {
		t.Helper()
		got, err := f.events.ListEvents(f.owner, &eventv1.ListEventsRequest{
			OrgId: f.orgID, Types: runtime, Filter: filter,
		})
		if err != nil {
			t.Fatal(err)
		}
		titles := make([]string, len(got.GetEvents()))
		for i, e := range got.GetEvents() {
			titles[i] = e.GetTitle() + "|" + e.GetSeverity() + "|" + e.GetRegion()
		}
		return titles
	}
	if got := list(t, nil); !slices.Equal(got, []string{
		"Recovered|normal|",
		"Deploy failed in us-ca-1, us-va-1|error|us-ca-1, us-va-1",
		"Degraded in us-va-1|warning|us-va-1",
	}) {
		t.Fatalf("runtime events = %v", got)
	}
	for name, tc := range map[string]struct {
		filter *eventv1.EventFilter
		want   int
	}{
		labelError:           {&eventv1.EventFilter{Severities: []string{labelError}}, 1},
		"warning or error":   {&eventv1.EventFilter{Severities: []string{"warning", labelError}}, 2},
		"region":             {&eventv1.EventFilter{Regions: []string{labelRegion}}, 1},
		"reason":             {&eventv1.EventFilter{Reasons: []string{"out_of_memory"}}, 1},
		"type":               {&eventv1.EventFilter{Types: []string{events.DeploymentFailed}}, 1},
		"producer":           {&eventv1.EventFilter{Producers: []string{labelAPI}}, 3},
		"unmatched producer": {&eventv1.EventFilter{Producers: []string{string(genDb.ProducerTypeAgent)}}, 0},
		"keys all apply": {
			&eventv1.EventFilter{Severities: []string{"warning", labelError}, Regions: []string{labelRegion}}, 1,
		},
	} {
		if got := list(t, tc.filter); len(got) != tc.want {
			t.Errorf("%s = %v, want %d events", name, got, tc.want)
		}
	}

	faceted, err := f.events.ListEvents(f.owner, &eventv1.ListEventsRequest{
		OrgId: f.orgID, Types: runtime, IncludeFacets: true,
		Filter: &eventv1.EventFilter{Severities: []string{labelError}},
	})
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int32{}
	for _, facet := range faceted.GetFacets() {
		for _, v := range facet.GetValues() {
			counts[facet.GetKey()+"="+v.GetValue()] = v.GetCount()
		}
	}
	for key, want := range map[string]int32{
		"severity=warning": 1, "severity=error": 1, "severity=normal": 1, "type=resource.recovered": 1,
		"region=us-va-1": 1, "reason=out_of_memory": 1,
	} {
		if counts[key] != want {
			t.Errorf("facet %s = %d, want %d (facets ignore the filter): %v", key, counts[key], want, counts)
		}
	}
}

func TestListEventsTitlesEveryOperationalType(t *testing.T) {
	t.Parallel()
	f := newEventFixture(t)
	orgID := uuid.MustParse(f.orgID)
	want := map[string]string{
		events.DeploymentCanceled:   "Deploy canceled",
		events.ResourceDeleted:      "Deleted",
		events.ClusterSilent:        "Cluster silent",
		events.ClusterRecovered:     "Cluster recovered",
		events.ClusterHealthChanged: "Cluster health changed",
	}
	types := make([]string, 0, len(want))
	for typ := range want {
		types = append(types, typ)
		if err := events.Observe(f.owner, f.queries, events.Observation{Type: typ, OrgID: &orgID}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := f.events.ListEvents(f.owner, &eventv1.ListEventsRequest{OrgId: f.orgID, Types: types})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.GetEvents()) != len(want) {
		t.Fatalf("listed %d events, want %d", len(got.GetEvents()), len(want))
	}
	for _, e := range got.GetEvents() {
		if e.GetTitle() != want[e.GetType()] {
			t.Errorf("%s title = %q, want %q", e.GetType(), e.GetTitle(), want[e.GetType()])
		}
	}
}

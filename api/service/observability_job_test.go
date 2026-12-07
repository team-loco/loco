package service

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/authz"
	genDb "github.com/team-loco/loco/api/gen/db"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
)

const (
	runIDAttribute = "loco.run.id"
	firstRunLine   = "first run"
	secondRunLine  = "second run"
)

func TestRunQueriesReadTheLinesOfThatRun(t *testing.T) {
	t.Parallel()
	ch := newTestClickHouse(t)
	f := newRunReportFixture(t)
	tick := time.Now().UTC().Truncate(time.Minute).Add(-time.Hour)
	f.record(t, f.report("job-first", jobSucceeded, tick))
	f.record(t, f.report("job-second", jobFailed, tick.Add(time.Minute)))
	runIDs := map[string]string{}
	for _, run := range f.runs(t) {
		runIDs[*run.JobUid] = run.ID.String()
	}
	if len(runIDs) != 2 {
		t.Fatalf("runs = %v, want the two reported", runIDs)
	}
	var workspace uuid.UUID
	if err := f.pool.QueryRow(context.Background(), "SELECT workspace_id FROM resources WHERE id = $1",
		f.resourceID).Scan(&workspace); err != nil {
		t.Fatal(err)
	}
	timestamp := time.Now().UTC().Add(-time.Minute)
	for jobUID, body := range map[string]string{"job-first": firstRunLine, "job-second": secondRunLine} {
		insertLogs(t, ch, timestamp, body, map[string]string{
			workspaceAttribute: workspace.String(), resourceAttribute: f.resourceID.String(),
			runIDAttribute: runIDs[jobUID],
		}, 1)
	}
	client := observabilityTestClient(t, NewObservabilityServer(ch, authz.New(f.queries), f.queries,
		observabilityTestConfig), map[string][]genDb.EntityScope{
		workspaceReader: {{EntityType: genDb.EntityTypeWorkspace, EntityID: workspace, Scope: genDb.ScopeRead}},
	})

	for query, want := range map[string][]string{
		"@run:" + runIDs["job-first"]:                  {firstRunLine},
		"-@run:" + runIDs["job-first"]:                 {secondRunLine},
		"@run:" + uuid.NewString():                     {},
		"@run:not-a-run":                               {},
		"@run:" + runIDs["job-second"] + " second":     {secondRunLine},
		"@run:" + strings.ToUpper(runIDs["job-first"]): {firstRunLine},
	} {
		t.Run(query, func(t *testing.T) {
			response, err := client.QueryLogs(callerContext(t, workspaceReader), &observabilityv1.QueryLogsRequest{
				Scope: &observabilityv1.Scope{WorkspaceId: workspace.String()},
				Params: &observabilityv1.QueryLogsParams{
					Query:     query,
					StartTime: timestamppb.New(timestamp),
					EndTime:   timestamppb.New(timestamp),
					PageSize:  2,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := logBodies(response.GetEntries()); !slices.Equal(got, want) {
				t.Errorf("bodies = %v, want %v", got, want)
			}
		})
	}
}

package service

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	"github.com/team-loco/loco/internal/systemtenant"
)

func TestOrgTelemetryStorageSumsWorkspacesIntoTheLargestOrgs(t *testing.T) {
	t.Parallel()
	pool := dbtest.NewPool(t)
	queries := genDb.New(pool)
	client := newTestClickHouse(t)
	large := seedTenant(t, pool, queries, "large@example.test", "large")
	small := seedTenant(t, pool, queries, "small@example.test", "small")
	seedTenant(t, pool, queries, "quiet@example.test", "quiet")
	now := time.Now()
	for workspace, rows := range map[string]int{
		large.workspace(t, "one").String(): 3000,
		large.workspace(t, "two").String(): 3000,
		small.workspace(t, "one").String(): 1000,
		systemtenant.WorkspaceID:           20000,
		uuid.NewString():                   20000,
	} {
		insertLogs(t, client, now, "a log line of the workspace "+workspace, map[string]string{
			workspaceAttribute: workspace,
		}, rows)
	}
	server := NewClusterAdminServer(pool, queries, time.Hour, time.Hour, testHeartbeatInterval, client)

	all, err := server.ListOrgTelemetryStorage(systemAdminContext(t), &clusterv1.ListOrgTelemetryStorageRequest{
		Limit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	orgs := all.GetOrgs()
	if len(orgs) != 2 || orgs[0].GetOrgId() != large.orgID.String() || orgs[0].GetOrgName() != "large" ||
		orgs[1].GetOrgId() != small.orgID.String() {
		t.Fatalf("orgs = %v, want large then small, and no org without telemetry", orgs)
	}
	if orgs[1].GetBytes() == 0 || orgs[0].GetBytes() <= orgs[1].GetBytes() {
		t.Errorf("large holds %d bytes, small %d, want both and large more", orgs[0].GetBytes(), orgs[1].GetBytes())
	}

	top, err := server.ListOrgTelemetryStorage(systemAdminContext(t), &clusterv1.ListOrgTelemetryStorageRequest{
		Limit: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(top.GetOrgs()) != 1 || top.GetOrgs()[0].GetOrgId() != large.orgID.String() {
		t.Errorf("top org = %v, want only large", top.GetOrgs())
	}
}

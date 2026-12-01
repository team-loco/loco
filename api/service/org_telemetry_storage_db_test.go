package service

import (
	"testing"
	"time"

	"github.com/google/uuid"

	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
)

func TestOrgTelemetryStorageNamesEachOrganization(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newTestClickHouse(t)
	cfg := testAgentConfig()
	server := NewClusterAdminServer(
		f.pool, f.queries, cfg.JoinTokenTTL, cfg.JoinTokenMaxTTL, testHeartbeatInterval, client,
	)
	org, gone := f.tenant.orgID.String(), uuid.NewString()
	now := time.Now()
	insertLogs(t, client, now, "a line of the organization", map[string]string{"loco.organization.id": org}, 100)
	insertLogs(t, client, now, "deleted", map[string]string{"loco.organization.id": gone}, 1)

	response, err := server.ListOrgTelemetryStorage(systemAdminContext(t), &clusterv1.ListOrgTelemetryStorageRequest{})
	if err != nil {
		t.Fatal(err)
	}
	orgs := response.GetOrgs()
	if len(orgs) != 2 {
		t.Fatalf("organizations = %v, want the organization and the deleted one", orgs)
	}
	named, deleted := orgs[0], orgs[1]
	if named.GetOrgId() != org || deleted.GetOrgId() != gone {
		t.Fatalf("organizations = %v, want %s then %s", orgs, org, gone)
	}
	if named.GetName() == "" {
		t.Errorf("organization %s has no name", org)
	}
	if named.GetLogBytes() == 0 {
		t.Errorf("organization %s has no log bytes", org)
	}
	if deleted.GetName() != "" {
		t.Errorf("deleted organization %s is named %q, want no name", gone, deleted.GetName())
	}
	if response.GetTotalBytes() < orgs[0].GetLogBytes()+orgs[1].GetLogBytes() {
		t.Errorf("total = %d, want at least the organizations' %v", response.GetTotalBytes(), orgs)
	}
}

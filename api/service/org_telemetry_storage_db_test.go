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
	if orgs[0].GetOrgId() != org || orgs[0].GetName() == "" || orgs[0].GetLogBytes() == 0 {
		t.Errorf("largest = %v, want organization %s by name with its log bytes", orgs[0], org)
	}
	if orgs[1].GetOrgId() != gone || orgs[1].GetName() != "" {
		t.Errorf("second = %v, want deleted organization %s without a name", orgs[1], gone)
	}
	if response.GetTotalBytes() < orgs[0].GetLogBytes()+orgs[1].GetLogBytes() {
		t.Errorf("total = %d, want at least the organizations' %v", response.GetTotalBytes(), orgs)
	}
}

package service

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/appdomain"
	"github.com/team-loco/loco/api/reqctx"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	domainv1 "github.com/team-loco/loco/gen/go/loco/domain/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const (
	domainsSecondCluster  = "eu-cluster"
	otherAppDomain        = "example.org"
	domainsServedHostname = "app.example.com"
	domainsFirst          = "a.test"
	domainsSecond         = "b.test"
	domainsThird          = "c.test"
	domainsPath           = "domains"
	domainsTwoRegionSpec  = `{"routing":{"port":8080},"regions":{` +
		`"us-ca-1":{"enabled":true,"cpu":"100m","memory":"64Mi","minReplicas":1,"maxReplicas":1},` +
		`"us-va-1":{"enabled":true,"cpu":"100m","memory":"64Mi","minReplicas":1,"maxReplicas":1}}}`
	domainsTwoRegionFile = `  new:
    port: 8080
    domains: [new.loco.test]
    regions:
      us-ca-1: { cpu: 100m, memory: 64Mi, replicas: { min: 1, max: 1 } }
      us-va-1: { cpu: 100m, memory: 64Mi, replicas: { min: 1, max: 1 } }
`
)

func (f *deployFixture) clusterDomains(t *testing.T, clusterID uuid.UUID) []string {
	t.Helper()
	var domains []string
	query := `SELECT domains FROM clusters WHERE id = $1`
	if err := f.pool.QueryRow(context.Background(), query, clusterID).Scan(&domains); err != nil {
		t.Fatalf("cluster domains: %v", err)
	}
	return domains
}

func (f *deployFixture) setClusterDomains(t *testing.T, clusterID uuid.UUID, domains ...string) {
	t.Helper()
	update := `UPDATE clusters SET domains = $2 WHERE id = $1`
	if _, err := f.pool.Exec(context.Background(), update, clusterID, append([]string{}, domains...)); err != nil {
		t.Fatalf("set cluster domains: %v", err)
	}
}

func (f *deployFixture) addRegionCluster(t *testing.T, domains ...string) uuid.UUID {
	t.Helper()
	dbtest.SeedRegion(t, f.pool, statusSecondRegion)
	insert := `
INSERT INTO clusters (platforms, name, region, provider, is_active, is_default, domains)
VALUES (ARRAY['linux/amd64'], $1, $2, 'kind', true, true, $3) RETURNING id`
	served := append([]string{}, domains...)
	var id uuid.UUID
	if err := f.pool.QueryRow(
		context.Background(),
		insert,
		domainsSecondCluster,
		statusSecondRegion,
		served,
	).Scan(&id); err != nil {
		t.Fatalf("add region cluster: %v", err)
	}
	setHeartbeats(t, f.pool, time.Now(), clusterHealthHealthy, id)
	return id
}

func TestRegisterAndHeartbeatRecordTheReportedDomains(t *testing.T) {
	t.Parallel()
	e := newEnrollmentFixture(t)
	clusterID, token := e.createCluster(t)
	key := newAgentKey(t)
	clusterKey := uuid.New()
	_, err := e.agent.Register(t.Context(), &agentv1.RegisterRequest{
		Region: testRegion, Role: clusterv1.ClusterRole_CLUSTER_ROLE_ALL,
		ClusterKey: clusterKey.String(),
		Enrollment: &agentv1.Enrollment{JoinToken: token, PublicKey: publicKeyBytes(t, key)},
		Domains:    []string{domainsSecond, domainsFirst, domainsFirst},
	})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if got := e.clusterDomains(t, clusterID); !slices.Equal(got, []string{domainsFirst, domainsSecond}) {
		t.Fatalf("domains after register = %v, want [a.test b.test]", got)
	}

	server := e.agentServer()
	reportCapabilities(
		t,
		server,
		clusterID,
		&agentv1.Heartbeat{Role: clusterv1.ClusterRole_CLUSTER_ROLE_ALL, Domains: []string{domainsThird}},
	)
	if got := e.clusterDomains(t, clusterID); !slices.Equal(got, []string{domainsThird}) {
		t.Fatalf("domains after heartbeat = %v, want [c.test]", got)
	}
	reportCapabilities(t, server, clusterID, &agentv1.Heartbeat{Role: clusterv1.ClusterRole_CLUSTER_ROLE_ALL})
	if got := e.clusterDomains(t, clusterID); len(got) != 0 {
		t.Fatalf("domains after an empty heartbeat = %v, want none", got)
	}
}

func TestRegisterRejectsAnInvalidDomain(t *testing.T) {
	t.Parallel()
	e := newEnrollmentFixture(t)
	_, token := e.createCluster(t)
	key := newAgentKey(t)
	_, err := e.agent.Register(t.Context(), &agentv1.RegisterRequest{
		Region: testRegion, Role: clusterv1.ClusterRole_CLUSTER_ROLE_ALL,
		ClusterKey: uuid.NewString(),
		Enrollment: &agentv1.Enrollment{JoinToken: token, PublicKey: publicKeyBytes(t, key)},
		Domains:    []string{"*.example.com"},
	})
	requireCode(t, err, connect.CodeInvalidArgument, "register with a wildcard domain")
}

func TestPlanRejectsADomainOneRegionsClusterDoesNotServe(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.serveDomains(t, applyAppDomain)
	f.addRegionCluster(t, otherAppDomain)

	resp, err := plan(t, f, planFileHeader+domainsTwoRegionFile, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(resp.GetOperations()) != 0 || len(resp.GetErrors()) != 1 {
		t.Fatalf("plan = %v, want one error and no operations", resp)
	}
	want := "a cluster the service deploys to does not serve the domain: new.loco.test is under loco.test, " +
		"which eu-cluster (us-va-1) does not serve"
	planErr := resp.GetErrors()[0]
	if planErr.GetPath() != domainsPath || planErr.GetMessage() != want {
		t.Fatalf("error = %v, want %q", planErr, want)
	}

	singleRegion := strings.Replace(domainsTwoRegionFile,
		"      us-va-1: { cpu: 100m, memory: 64Mi, replicas: { min: 1, max: 1 } }\n", "", 1)
	resp, err = plan(t, f, planFileHeader+singleRegion, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(resp.GetErrors()) != 0 {
		t.Fatalf("errors = %v, want none for the region whose cluster serves the domain", resp.GetErrors())
	}
}

func TestPlanRejectsADomainNoClusterServes(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.markClustersHealthy(t)
	file := planFileHeader + strings.Replace(planFileNew, "routing: {}", "domains: [new.loco.test]", 1)

	resp, err := plan(t, f, file, f.workspaceReadScopes(t))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	want := "domain is not under an app domain any cluster serves: new.loco.test"
	if len(resp.GetErrors()) != 1 || resp.GetErrors()[0].GetMessage() != want {
		t.Fatalf("errors = %v, want %q", resp.GetErrors(), want)
	}
}

func TestCreateResourceDomainNamesTheClustersMissingTheDomain(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newDomainClient(t, f)
	f.addRegionCluster(t, otherAppDomain)
	seedDeployment(t, f, domainsTwoRegionSpec)

	err := client.add(domainsServedHostname)
	wantCode(t, err, connect.CodeFailedPrecondition)
	if !strings.Contains(err.Error(), "which eu-cluster (us-va-1) does not serve") {
		t.Fatalf("err = %v, want it to name eu-cluster", err)
	}
	if n := f.count(t, `SELECT count(*) FROM resource_domains WHERE resource_id = $1`); n != 0 {
		t.Fatalf("%d domains after a rejected add, want 0", n)
	}
}

func TestCreateResourceDomainNeedsTheDomainOnTheClusterThatRunsIt(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newDomainClient(t, f)
	id, err := f.deployTo(t.Context(), f.otherCluster, staticSpec)
	if err != nil {
		t.Fatalf("deploy to c2: %v", err)
	}
	if _, updateErr := f.pool.Exec(
		t.Context(),
		`UPDATE deployment_requests SET spec = spec || '{"platform":"linux/amd64","port":8080}' WHERE id = $1`,
		id,
	); updateErr != nil {
		t.Fatal(updateErr)
	}
	f.setClusterDomains(t, f.otherCluster)

	err = client.add(domainsServedHostname)
	wantCode(t, err, connect.CodeFailedPrecondition)
	if !strings.Contains(err.Error(), "which c2 (us-ca-1) does not serve") {
		t.Fatalf("err = %v, want it to name c2, the cluster the resource runs on", err)
	}
}

func TestAppSubdomainIsUniquePerDomain(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newDomainClient(t, f)
	f.serveDomains(t, testAppDomain, otherAppDomain)

	insert := `
INSERT INTO resource_domains (resource_id, environment_id, domain, domain_source, subdomain_label, app_domain)
VALUES ($1, $2, $3, 'app', 'api', $4)`
	other := f.addService(t, "other")
	if _, err := f.pool.Exec(t.Context(), insert, other, f.envID, "api."+testAppDomain, testAppDomain); err != nil {
		t.Fatalf("add api.%s to another service: %v", testAppDomain, err)
	}
	if err := client.addUnder("api", otherAppDomain); err != nil {
		t.Fatalf("add the same label under %s: %v", otherAppDomain, err)
	}
	if err := client.removeByID(client.domainID(t, "api."+otherAppDomain)); err != nil {
		t.Fatalf("remove api.%s: %v", otherAppDomain, err)
	}
	wantCode(t, client.add("api."+testAppDomain), connect.CodeAlreadyExists)

	_, err := f.pool.Exec(t.Context(), insert, f.resourceID, f.envID, "api-copy."+testAppDomain, testAppDomain)
	if !isUniqueViolation(err, pgAppSubdomainUnique) {
		t.Fatalf("insert a second api label under example.com: err = %v, want a unique violation", err)
	}
}

func TestListAppDomainsListsTheRegionsWhoseClusterServesEachDomain(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newDomainClient(t, f)
	f.setClusterDomains(t, f.clusterID, domainsFirst, domainsSecond)
	f.setClusterDomains(t, f.otherCluster, "shadowed.test")
	f.addRegionCluster(t, domainsSecond)
	staging := f.addStagingEnvironment(t)

	scopes := f.workspaceReadScopes(t)
	ctx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{Scopes: scopes})
	resp, err := client.server.ListAppDomains(ctx, &domainv1.ListAppDomainsRequest{
		EnvironmentId: f.envID.String(),
	})
	if err != nil {
		t.Fatalf("ListAppDomains: %v", err)
	}
	got := map[string][]string{}
	for _, domain := range resp.GetAppDomains() {
		got[domain.GetDomain()] = domain.GetRegions()
	}
	want := map[string][]string{domainsFirst: {testRegion}, domainsSecond: {testRegion, statusSecondRegion}}
	if len(got) != len(want) {
		t.Fatalf("domains = %v, want %v", got, want)
	}
	for domain, regions := range want {
		if !slices.Equal(got[domain], regions) {
			t.Fatalf("domains = %v, want %v", got, want)
		}
	}

	resp, err = client.server.ListAppDomains(ctx, &domainv1.ListAppDomainsRequest{
		EnvironmentId: staging.String(),
	})
	if err != nil {
		t.Fatalf("ListAppDomains staging: %v", err)
	}
	if len(resp.GetAppDomains()) != len(want) {
		t.Fatalf("staging domains = %v, want the same eligible domains as production", resp.GetAppDomains())
	}
	for _, domain := range resp.GetAppDomains() {
		if !slices.Equal(domain.GetRegions(), want[domain.GetDomain()]) {
			t.Fatalf("staging domain = %v, want the same eligible regions as production", domain)
		}
	}

	resourceScopes := []genDb.EntityScope{
		{EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeAdmin},
	}
	denied := reqctx.WithPrincipal(context.Background(), reqctx.Principal{Scopes: resourceScopes})
	_, err = client.server.ListAppDomains(denied, &domainv1.ListAppDomainsRequest{
		EnvironmentId: f.envID.String(),
	})
	wantCode(t, err, connect.CodeNotFound)
}

func TestAClusterThatStopsServingADomainKeepsTheHostnameAndDegradesTheRegion(t *testing.T) {
	t.Parallel()
	f := newResourceStatusFixture(t)
	f.setClusterDomains(t, f.clusterID, testAppDomain)
	insert := `
INSERT INTO resource_domains
    (resource_id, environment_id, domain, domain_source, subdomain_label, app_domain)
VALUES ($1, $2, $3, 'app', 'app', $4)`
	_, err := f.pool.Exec(
		context.Background(),
		insert,
		f.resourceID,
		f.envID,
		domainsServedHostname,
		testAppDomain,
	)
	if err != nil {
		t.Fatalf("assign hostname: %v", err)
	}
	f.deployProduction(t, 1)
	f.ready(t, f.clusterID, 1)
	f.assertProduction(t, resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY, wantRegion{
		region: testRegion, status: resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY,
		ready: 1, desired: 1, deployment: deploymentv1.PlacementStatus_PLACEMENT_STATUS_RUNNING,
	})

	reportCapabilities(t, f.agentServer(), f.clusterID, &agentv1.Heartbeat{
		Role: clusterv1.ClusterRole_CLUSTER_ROLE_ALL,
	})
	f.assertProduction(t, resourcev1.ResourceStatus_RESOURCE_STATUS_DEGRADED, wantRegion{
		region: testRegion, status: resourcev1.ResourceStatus_RESOURCE_STATUS_DEGRADED,
		ready: 1, desired: 1, deployment: deploymentv1.PlacementStatus_PLACEMENT_STATUS_RUNNING,
		message: regionMessageDomainsUnserved + domainsServedHostname,
	})
	if n := f.count(t, `SELECT count(*) FROM resource_domains WHERE resource_id = $1`); n != 1 {
		t.Fatalf("%d domains after the cluster dropped the domain, want the assignment kept", n)
	}

	reportCapabilities(t, f.agentServer(), f.clusterID, &agentv1.Heartbeat{
		Role:    clusterv1.ClusterRole_CLUSTER_ROLE_ALL,
		Domains: []string{testAppDomain},
	})
	f.heartbeat(t, f.clusterID, time.Now(), clusterHealthHealthy)
	f.assertProduction(t, resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY, wantRegion{
		region: testRegion, status: resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY,
		ready: 1, desired: 1, deployment: deploymentv1.PlacementStatus_PLACEMENT_STATUS_RUNNING,
	})
}

func (c *domainClient) addUnder(label, appDomain string) error {
	input := &domainv1.DomainInput{
		DomainSource: domainv1.DomainSource_DOMAIN_SOURCE_APP,
		Subdomain:    &label,
		AppDomain:    &appDomain,
	}
	resourceID := c.f.resourceID.String()
	req := &domainv1.CreateResourceDomainRequest{
		ResourceId:    resourceID,
		EnvironmentId: c.f.envID.String(),
		Domain:        input,
	}
	_, err := c.server.CreateResourceDomain(c.ctx, req)
	return err
}

func TestDomainRPCsRefuseAStoresHostname(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newDomainClient(t, f)
	f.serveDomains(t, testAppDomain)
	hostname := "files." + testAppDomain
	if _, err := f.pool.Exec(
		t.Context(), `UPDATE clusters SET object_store_hostname = $2 WHERE id = $1`, f.otherCluster, hostname,
	); err != nil {
		t.Fatal(err)
	}
	if err := client.add("ok." + testAppDomain); err != nil {
		t.Fatalf("add ok: %v", err)
	}
	_, updateErr := client.server.UpdateResourceDomain(client.ctx, &domainv1.UpdateResourceDomainRequest{
		DomainId: client.domainID(t, "ok."+testAppDomain), Domain: &hostname,
	})
	_, checkErr := client.server.CheckDomainAvailability(
		client.ctx, &domainv1.CheckDomainAvailabilityRequest{Domain: hostname},
	)
	for call, err := range map[string]error{
		"create": client.add(hostname), "update": updateErr, "check": checkErr,
	} {
		if err == nil || !strings.Contains(err.Error(), appdomain.ErrReservedHostname.Error()) {
			t.Errorf("%s with the store's hostname: %v, want %v", call, err, appdomain.ErrReservedHostname)
		}
	}
}

func TestDomainRPCsRejectLabelsThatAreNotDNSLabels(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newDomainClient(t, f)
	f.serveDomains(t, testAppDomain)
	bad := "Store_Front." + testAppDomain

	err := client.addUnder("Store_Front", testAppDomain)
	wantCode(t, err, connect.CodeInvalidArgument)
	if !strings.Contains(err.Error(), "RFC 1123") {
		t.Fatalf("create err = %v, want it to name the RFC 1123 rule", err)
	}

	if addErr := client.add("ok." + testAppDomain); addErr != nil {
		t.Fatalf("add ok: %v", addErr)
	}
	id := client.domainID(t, "ok."+testAppDomain)
	update := &domainv1.UpdateResourceDomainRequest{DomainId: id, Domain: &bad}
	_, err = client.server.UpdateResourceDomain(client.ctx, update)
	wantCode(t, err, connect.CodeInvalidArgument)

	_, err = client.server.CheckDomainAvailability(client.ctx, &domainv1.CheckDomainAvailabilityRequest{Domain: bad})
	wantCode(t, err, connect.CodeInvalidArgument)
	free := &domainv1.CheckDomainAvailabilityRequest{Domain: "free." + testAppDomain}
	resp, err := client.server.CheckDomainAvailability(client.ctx, free)
	if err != nil || !resp.GetIsAvailable() {
		t.Fatalf("availability of a valid free label = %v, %v", resp, err)
	}
}

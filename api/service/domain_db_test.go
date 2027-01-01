package service

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	domainv1 "github.com/team-loco/loco/gen/go/loco/domain/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

const (
	testSecondDomain = "alt.example.com"
	testAppDomain    = "example.com"
	domainRaceRounds = 25
)

type domainClient struct {
	server *DomainServer
	ctx    context.Context
	f      *deployFixture
}

func newDomainClient(t *testing.T, f *deployFixture) *domainClient {
	t.Helper()
	scopes := []genDb.EntityScope{
		{EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeWrite},
	}
	scoped := reqctx.WithPrincipal(context.Background(), reqctx.Principal{Scopes: scopes})
	// Domain tests outlast one heartbeat window on a loaded machine; heartbeat eligibility has its own tests.
	server := NewDomainServer(f.pool, f.queries, testServiceDefaults(), time.Hour)
	f.serveDomains(t, testAppDomain)
	return &domainClient{server: server, ctx: scoped, f: f}
}

func (c *domainClient) domainID(t *testing.T, domain string) string {
	t.Helper()
	var id uuid.UUID
	lookup := `SELECT id FROM resource_domains WHERE resource_id = $1 AND domain = $2`
	if err := c.f.pool.QueryRow(context.Background(), lookup, c.f.resourceID, domain).Scan(&id); err != nil {
		t.Fatalf("find domain %s: %v", domain, err)
	}
	return id.String()
}

func (c *domainClient) removeByID(id string) error {
	req := &domainv1.DeleteResourceDomainRequest{DomainId: id}
	_, err := c.server.DeleteResourceDomain(c.ctx, req)
	return err
}

func (c *domainClient) add(domain string) error {
	label := strings.TrimSuffix(domain, "."+testAppDomain)
	return c.addUnder(label, testAppDomain)
}

func removeDomain(t *testing.T, f *deployFixture, domain string) error {
	t.Helper()
	client := newDomainClient(t, f)
	id := client.domainID(t, domain)
	return client.removeByID(id)
}

func TestDomainNeedsAPort(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newDomainClient(t, f)
	if _, err := f.pool.Exec(
		context.Background(),
		`UPDATE resource_environments SET spec = '{}' WHERE resource_id = $1 AND environment_id = $2`,
		f.resourceID, f.envID,
	); err != nil {
		t.Fatalf("drop the port: %v", err)
	}
	err := client.add("worker." + testAppDomain)
	if !errors.Is(err, errDomainWithoutPort) {
		t.Fatalf("domain on a portless service error = %v, want %v", err, errDomainWithoutPort)
	}
}

func TestDomainUsesTheDefaultEnvironmentsDeploymentPorts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		resourcePort bool
		runtimePort  bool
	}{
		{"web deployment from worker resource", false, true},
		{"worker deployment from web resource", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDeployFixture(t)
			client := newDomainClient(t, f)
			if !tc.resourcePort {
				if _, err := f.pool.Exec(
					t.Context(),
					`UPDATE resource_environments SET spec = '{}' WHERE resource_id = $1 AND environment_id = $2`,
					f.resourceID, f.envID,
				); err != nil {
					t.Fatal(err)
				}
			}
			params := f.paramsFor(f.clusterID)
			if tc.runtimePort {
				params.Spec = []byte(`{"platform":"linux/amd64","port":9090}`)
			}
			counts, err := f.counts(t.Context(), f.queries)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.runtimePort {
				// A retired web deployment must not make the current worker accept domains.
				retired := params
				retired.Spec = []byte(`{"platform":"linux/amd64","port":8080}`)
				if _, err = f.queries.CreateDeployment(t.Context(), retired.CreateDeploymentParams); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = recordTestDeployment(t.Context(), f.queries, counts, params, serviceSpecPayload); err != nil {
				t.Fatal(err)
			}
			params.EnvironmentID = f.addEnvironment(t, "domain-port-isolation")
			params.Spec = []byte(`{"platform":"linux/amd64","port":8080}`)
			if tc.runtimePort {
				params.Spec = []byte(`{"platform":"linux/amd64"}`)
			}
			if _, err = recordTestDeployment(t.Context(), f.queries, counts, params, serviceSpecPayload); err != nil {
				t.Fatal(err)
			}
			err = client.add("runtime." + testAppDomain)
			if tc.runtimePort && err != nil {
				t.Fatalf("domain on web deployment: %v", err)
			}
			if !tc.runtimePort && !errors.Is(err, errDomainWithoutPort) {
				t.Fatalf("domain on worker deployment: %v, want %v", err, errDomainWithoutPort)
			}
		})
	}
}

func TestConcurrentDomainAddAndRemoveKeepAtMostOneDomain(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newDomainClient(t, f)
	for round := range domainRaceRounds {
		removed := fmt.Sprintf("old-%d.example.com", round)
		added := fmt.Sprintf("new-%d.example.com", round)
		f.addDomain(t, removed)
		removedID := client.domainID(t, removed)

		var wg sync.WaitGroup
		var removeErr, addErr error
		wg.Go(func() { removeErr = client.removeByID(removedID) })
		wg.Go(func() { addErr = client.add(added) })
		wg.Wait()

		if removeErr != nil {
			t.Fatalf("round %d: remove %s: %v", round, removed, removeErr)
		}
		if addErr != nil && !errors.Is(addErr, errResourceHasDomain) {
			t.Fatalf("round %d: add %s: %v", round, added, addErr)
		}
		if n := f.count(t, `SELECT count(*) FROM resource_domains WHERE resource_id = $1`); n > 1 {
			t.Fatalf("round %d: %d domains, want at most 1", round, n)
		}
		reset := `DELETE FROM resource_domains WHERE resource_id = $1`
		if _, err := f.pool.Exec(context.Background(), reset, f.resourceID); err != nil {
			t.Fatalf("round %d: reset domains: %v", round, err)
		}
	}
}

func TestASecondDomainInAnEnvironmentIsRejected(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newDomainClient(t, f)
	if err := client.add(testDomain); err != nil {
		t.Fatalf("add: %v", err)
	}

	err := client.add(testSecondDomain)
	if !errors.Is(err, errResourceHasDomain) {
		t.Fatalf("second domain error = %v, want %v", err, errResourceHasDomain)
	}
	wantCode(t, err, connect.CodeFailedPrecondition)
	if n := f.count(t, `SELECT count(*) FROM resource_domains WHERE resource_id = $1`); n != 1 {
		t.Fatalf("%d domains after a rejected add, want 1", n)
	}
	if got := domainEvents(t, f, testSecondDomain); len(got) != 0 {
		t.Fatalf("domain events after a rejected add = %+v, want none", got)
	}
}

func TestRemovingTheOnlyDomainMakesTheRunningDeploymentPrivate(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	f.addDomain(t, testDomain)
	if _, err := createTestDeployment(t, f, sameRegionSpec); err != nil {
		t.Fatalf("create deployment: %v", err)
	}
	if routing := desiredPayload(t, f).AppSpec.ServiceSpec.Routing; routing == nil {
		t.Fatal("routing is nil before the domain is removed")
	}

	if err := removeDomain(t, f, testDomain); err != nil {
		t.Fatalf("remove the only domain: %v", err)
	}
	if n := f.count(t, `SELECT count(*) FROM resource_domains WHERE resource_id = $1`); n != 0 {
		t.Fatalf("%d domains left, want 0", n)
	}

	if routing := desiredPayload(t, f).AppSpec.ServiceSpec.Routing; routing != nil {
		t.Fatalf("routing = %+v after the domain was removed, want none", routing)
	}
	if _, err := createTestDeployment(t, f, sameRegionSpec); err != nil {
		t.Fatalf("redeploy: %v", err)
	}
	if routing := desiredPayload(t, f).AppSpec.ServiceSpec.Routing; routing != nil {
		t.Fatalf("routing = %+v on a deployment without a domain, want none", routing)
	}
}

type domainEventRow struct {
	eventType string
	subjectID string
}

func domainEvents(t *testing.T, f *deployFixture, domain string) []domainEventRow {
	t.Helper()
	query := `SELECT action, target_id FROM audit_log WHERE target_type = $1 AND data->>$2 = $3 ORDER BY seq`
	rows, err := f.pool.Query(context.Background(), query, events.SubjectDomain, events.FieldDomain, domain)
	if err != nil {
		t.Fatalf("list domain events: %v", err)
	}
	defer rows.Close()
	var out []domainEventRow
	for rows.Next() {
		var row domainEventRow
		var subjectID uuid.UUID
		if scanErr := rows.Scan(&row.eventType, &subjectID); scanErr != nil {
			t.Fatalf("scan domain event: %v", scanErr)
		}
		row.subjectID = subjectID.String()
		out = append(out, row)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		t.Fatalf("read domain events: %v", rowsErr)
	}
	return out
}

func TestAddingAndRemovingTheLastDomainRecordEvents(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newDomainClient(t, f)

	if err := client.add(testDomain); err != nil {
		t.Fatalf("add: %v", err)
	}
	id := client.domainID(t, testDomain)
	if err := client.removeByID(id); err != nil {
		t.Fatalf("remove the last domain: %v", err)
	}

	for _, kind := range []string{audit.DomainCreated, audit.DomainDeleted} {
		data := wantEnvironmentRecord(t, f, f.resourceID, f.envID, kind).GetData().AsMap()
		if data[events.FieldDomainSource] != "app" {
			t.Fatalf("%s data = %v, want an app domain", kind, data)
		}
	}
	got := domainEvents(t, f, testDomain)
	want := []domainEventRow{
		{eventType: audit.DomainCreated, subjectID: id},
		{eventType: audit.DomainDeleted, subjectID: id},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("domain events = %+v, want %+v", got, want)
	}
}

func TestDomainRenameNotifiesTheAgentAndPreservesPlacementSettings(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newDomainClient(t, f)
	if err := client.add(testDomain); err != nil {
		t.Fatal(err)
	}
	if _, err := createTestDeployment(t, f, sameRegionSpec); err != nil {
		t.Fatal(err)
	}
	before := desiredPayload(t, f)
	listener, err := f.pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Release()
	if _, listenErr := listener.Exec(context.Background(), "LISTEN placements"); listenErr != nil {
		t.Fatal(listenErr)
	}
	defer func() {
		if _, unlistenErr := listener.Exec(context.Background(), "UNLISTEN placements"); unlistenErr != nil {
			t.Error(unlistenErr)
		}
	}()
	request := &domainv1.UpdateResourceDomainRequest{
		DomainId: client.domainID(t, testDomain),
		Domain:   new(testSecondDomain),
	}
	if _, updateErr := client.server.UpdateResourceDomain(client.ctx, request); updateErr != nil {
		t.Fatal(updateErr)
	}
	wantEnvironmentRecord(t, f, f.resourceID, f.envID, audit.DomainUpdated)
	after := desiredPayload(t, f)
	if after.AppSpec.ServiceSpec.Routing.HostName != testSecondDomain {
		t.Fatalf("route = %+v", after.AppSpec.ServiceSpec.Routing)
	}
	before.AppSpec.ServiceSpec.Routing.HostName = testSecondDomain
	if !reflect.DeepEqual(before, after) {
		t.Fatal("rename changed placement fields other than its hostname")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	notification, err := listener.Conn().WaitForNotification(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if notification.Payload != f.clusterID.String() {
		t.Fatalf("notification = %s", notification.Payload)
	}
}

func TestAddingTheFirstDomainUpdatesAPrivatePlacement(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	other := f.addOtherRegionCluster(t)
	seedDeployment(t, f, domainsTwoRegionSpec)
	worker := imageService()
	worker.Port = nil
	if _, err := deployService(t, f, worker); err != nil {
		t.Fatal(err)
	}
	before := f.placement(t, f.clusterID)
	request := healthRequest(f, f.envID, imageService(), false)
	request.Regions = []string{otherRegion}
	if _, err := deployRequest(t, f, request); err != nil {
		t.Fatal(err)
	}
	client := newDomainClient(t, f)
	if err := client.add(testDomain); err != nil {
		t.Fatal(err)
	}
	if after := f.placement(t, f.clusterID); !reflect.DeepEqual(before, after) {
		t.Fatal("adding a domain changed the worker placement")
	}
	payload, err := decodePlacement(f.placement(t, other))
	if err != nil {
		t.Fatal(err)
	}
	route := payload.AppSpec.ServiceSpec.Routing
	if route == nil || route.HostName != testDomain || route.PathPrefix != "/" ||
		route.IdleTimeout != testIdleTimeout {
		t.Fatalf("route = %+v", route)
	}
}

func TestUpdateResourceDomainKeepsUnchangedRouting(t *testing.T) {
	t.Parallel()
	for name, requested := range map[string]*string{"absent domain field": nil, "existing hostname": new(testDomain)} {
		t.Run(name, func(t *testing.T) {
			f := newDeployFixture(t)
			client := newDomainClient(t, f)
			if err := client.add(testDomain); err != nil {
				t.Fatal(err)
			}
			if _, err := createTestDeployment(t, f, sameRegionSpec); err != nil {
				t.Fatal(err)
			}
			id := client.domainID(t, testDomain)
			before, err := f.queries.GetResourceDomainByID(t.Context(), uuid.MustParse(id))
			if err != nil {
				t.Fatal(err)
			}
			placement := f.placement(t, f.clusterID)
			revision := getEnvironment(t, f).GetRevision()
			f.serveDomains(t, "unrelated.example.test")
			records := optionalAuditCount(t, f)
			_, err = client.server.UpdateResourceDomain(client.ctx, &domainv1.UpdateResourceDomainRequest{
				DomainId: id, Domain: requested,
			})
			if err != nil {
				t.Fatal(err)
			}
			after, err := f.queries.GetResourceDomainByID(t.Context(), uuid.MustParse(id))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Fatal("unchanged domain rewrote the domain record")
			}
			if got := f.placement(t, f.clusterID).DesiredRevision; got != placement.DesiredRevision {
				t.Fatalf("placement revision = %d, want %d", got, placement.DesiredRevision)
			}
			if got := getEnvironment(t, f).GetRevision(); got != revision {
				t.Fatalf("environment revision = %d, want %d", got, revision)
			}
			if got := optionalAuditCount(t, f); got != records {
				t.Fatalf("audit records = %d, want %d", got, records)
			}
		})
	}
}

func TestUpdateResourceDomainAppliesAfterAConcurrentEdit(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newDomainClient(t, f)
	if err := client.add(testDomain); err != nil {
		t.Fatal(err)
	}
	id := client.domainID(t, testDomain)
	other, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rollbackOnCleanup(t, other)
	const rename = `UPDATE resource_domains SET domain = $2 WHERE id = $1`
	if _, err = other.Exec(t.Context(), rename, id, testSecondDomain); err != nil {
		t.Fatal(err)
	}
	updated := make(chan error, 1)
	go func() {
		_, updateErr := client.server.UpdateResourceDomain(client.ctx, &domainv1.UpdateResourceDomainRequest{
			DomainId: id, Domain: new(testDomain),
		})
		updated <- updateErr
	}()
	dbtest.WaitForLockWaiters(t, f.pool, 1)
	if err = other.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err = <-updated; err != nil {
		t.Fatal(err)
	}
	if got := client.domainID(t, testDomain); got != id {
		t.Fatalf("domain %s belongs to %s, want %s", testDomain, got, id)
	}
	record := wantEnvironmentRecord(t, f, f.resourceID, f.envID, audit.DomainUpdated)
	change := record.GetChanges()[events.FieldDomain]
	before, after := change.GetBefore().GetStringValue(), change.GetAfter().GetStringValue()
	if before != testSecondDomain || after != testDomain {
		t.Fatalf("recorded change = %q to %q, want %q to %q", before, after, testSecondDomain, testDomain)
	}
}

func TestUpdateResourceDomainRejectsATakenDomain(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newDomainClient(t, f)
	if err := client.add(testDomain); err != nil {
		t.Fatalf("add %s: %v", testDomain, err)
	}
	insert := insertAppDomain
	if _, err := f.pool.Exec(t.Context(), insert, f.addService(t, "owner"), f.envID, testSecondDomain); err != nil {
		t.Fatalf("add %s to another service: %v", testSecondDomain, err)
	}
	domainID := client.domainID(t, testDomain)
	request := &domainv1.UpdateResourceDomainRequest{DomainId: domainID, Domain: new(testSecondDomain)}
	_, err := client.server.UpdateResourceDomain(client.ctx, request)
	wantCode(t, err, connect.CodeAlreadyExists)
	if got := client.domainID(t, testDomain); got != domainID {
		t.Fatal("rejected update changed the domain")
	}
}

func TestDomainChangeRollsBackWhenPlacementCannotBeUpdated(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	client := newDomainClient(t, f)
	if err := client.add(testDomain); err != nil {
		t.Fatal(err)
	}
	if _, err := createTestDeployment(t, f, sameRegionSpec); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(
		context.Background(),
		`UPDATE placements SET desired_spec = '{}' WHERE resource_id = $1`,
		f.resourceID,
	); err != nil {
		t.Fatal(err)
	}
	domainID := client.domainID(t, testDomain)
	request := &domainv1.UpdateResourceDomainRequest{DomainId: domainID, Domain: new(testSecondDomain)}
	_, err := client.server.UpdateResourceDomain(client.ctx, request)
	wantServerFailure(t, err)
	if got := client.domainID(t, testDomain); got != domainID {
		t.Fatal("failed placement update changed the domain")
	}
	if got := f.placement(t, f.clusterID).DesiredRevision; got != 1 {
		t.Fatalf("revision = %d, want 1", got)
	}
}

func serviceSpecPayload(_ uuid.UUID) ([]byte, error) {
	return []byte(`{"app_spec":{"serviceSpec":{"deployment":{}}}}`), nil
}

func TestDomainRPCUsesTheSelectedEnvironmentsPortAndDomain(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name                        string
		productionPort, stagingPort bool
	}{
		{"production worker, staging web", false, true},
		{"production web, staging worker", true, false},
		{"a domain in each environment", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newDeployFixture(t)
			staging := f.addStagingEnvironment(t)
			worker := strings.Replace(sameRegionSpec, `"routing":{"port":8080},`, "", 1)
			productionSpec, stagingSpec := sameRegionSpec, sameRegionSpec
			if !tc.productionPort {
				productionSpec = worker
			}
			if !tc.stagingPort {
				stagingSpec = worker
			}
			if _, err := f.queries.UpdateResourceEnvironmentSpec(
				t.Context(),
				genDb.UpdateResourceEnvironmentSpecParams{
					ResourceID:    f.resourceID,
					EnvironmentID: f.envID,
					Spec:          []byte(productionSpec),
				},
			); err != nil {
				t.Fatal(err)
			}
			if _, err := f.queries.UpsertResourceEnvironment(
				t.Context(),
				genDb.UpsertResourceEnvironmentParams{
					ResourceID:    f.resourceID,
					EnvironmentID: staging,
					WorkspaceID:   f.workspaceID(t),
					Spec:          []byte(stagingSpec),
					SpecVersion:   specVersion,
				},
			); err != nil {
				t.Fatal(err)
			}
			client := newDomainClient(t, f)
			productionDomain := "production." + testAppDomain
			if tc.productionPort {
				if err := client.add(productionDomain); err != nil {
					t.Fatal(err)
				}
			}
			before := testResourceConfiguration(t, f.queries, f.resourceID, f.envID)
			revision := f.revision(t, f.envID)
			create := func(label string) (*domainv1.CreateResourceDomainResponse, error) {
				return client.server.CreateResourceDomain(
					client.ctx,
					&domainv1.CreateResourceDomainRequest{
						ResourceId:    f.resourceID.String(),
						EnvironmentId: staging.String(),
						Domain: &domainv1.DomainInput{
							DomainSource: domainv1.DomainSource_DOMAIN_SOURCE_APP,
							Subdomain:    &label,
							AppDomain:    new(testAppDomain),
						},
					},
				)
			}
			created, err := create(stagingName)
			if !tc.stagingPort {
				if !errors.Is(err, errDomainWithoutPort) {
					t.Fatalf("staging worker domain error = %v, want selected-environment port refusal", err)
				}
			} else {
				if err != nil {
					t.Fatalf("staging domain rejected because production is a worker: %v", err)
				}
				domain, getErr := f.queries.GetResourceDomainByID(t.Context(), uuid.MustParse(created.GetDomainId()))
				if getErr != nil || domain.EnvironmentID != staging {
					t.Fatalf(
						"created domain environment = %s (%v), want staging %s",
						domain.EnvironmentID,
						getErr,
						staging,
					)
				}
				resources := NewResourceServer(
					f.pool,
					f.queries,
					testServiceDefaults(),
					testClusterSilentAfter,
					limits.Defaults(),
					nil,
					nil,
					nil,
					nil,
				)
				response, getErr := resources.GetResource(
					f.tenant.owner(t),
					&resourcev1.GetResourceRequest{
						Key: &resourcev1.GetResourceRequest_ResourceId{ResourceId: f.resourceID.String()},
					},
				)
				if getErr != nil {
					t.Fatal(getErr)
				}
				found := slices.ContainsFunc(
					response.GetResource().GetDomains(),
					func(domain *domainv1.ResourceDomain) bool {
						return domain.GetId() == created.GetDomainId() && domain.GetEnvironmentId() == staging.String()
					},
				)
				if !found {
					t.Fatalf("resource response omitted staging association: %v", response)
				}
			}
			if after := testResourceConfiguration(
				t,
				f.queries,
				f.resourceID,
				f.envID,
			); !reflect.DeepEqual(before, after) ||
				f.revision(t, f.envID) != revision {
				t.Fatal("staging domain operation changed production configuration or revision")
			}
			if tc.productionPort {
				domain, domainErr := environmentHostname(t.Context(), f.queries, f.resourceID, f.envID)
				if domainErr != nil || domain != productionDomain {
					t.Fatalf("production domain = %q (%v), want %s", domain, domainErr, productionDomain)
				}
			}
		})
	}
}

package service

import (
	"context"
	"reflect"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/reqctx"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func scaleResource(t *testing.T, f *deployFixture, replicas int32) error {
	t.Helper()
	return scaleResourceIn(t, f, f.envID, replicas)
}

func scaleResourceIn(t *testing.T, f *deployFixture, environmentID uuid.UUID, replicas int32) error {
	t.Helper()
	server := NewResourceServer(
		f.pool,
		f.queries,
		testServiceDefaults(),
		testClusterSilentAfter,
		limits.Defaults(),
		nil,
		nil,
		nil,
		BucketConfig{},
	)
	scopes := []genDb.EntityScope{
		{EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: genDb.ScopeWrite},
	}
	ctx := reqctx.WithPrincipal(
		context.Background(),
		reqctx.Principal{ActorType: genDb.DeploymentActorTypeUser, Method: genDb.DeploymentMethodWeb, Scopes: scopes},
	)
	req := &resourcev1.ScaleResourceRequest{
		ResourceId:    f.resourceID.String(),
		EnvironmentId: environmentID.String(),
		Replicas:      &replicas,
	}
	_, err := server.ScaleResource(ctx, req)
	return err
}

func TestScaleResourceRejectsReplicasTheControllerRejects(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := createTestDeployment(t, f, sameRegionSpec); err != nil {
		t.Fatalf("create deployment: %v", err)
	}

	f.finishRollouts(t)
	err := scaleResource(t, f, 15)
	wantCode(t, err, connect.CodeInvalidArgument)
	if n := f.count(t, `SELECT count(*) FROM deployments WHERE resource_id = $1`); n != 1 {
		t.Fatalf("%d deployments after a rejected scale, want 1", n)
	}
	replicas := desiredPayload(t, f).AppSpec.ServiceSpec.Resources.Replicas
	if replicas.Min != 1 || replicas.Max != 1 {
		t.Fatalf("desired replicas = %+v, want the original 1-1", replicas)
	}
}

// A deployment spec the API stored and cannot read back is a server fault, not the caller's.
func TestScaleResourceWithAnUnreadableStoredSpecIsAServerFailure(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := createTestDeployment(t, f, sameRegionSpec); err != nil {
		t.Fatalf("create deployment: %v", err)
	}
	f.finishRollouts(t)
	corrupt := `UPDATE deployment_requests SET spec = '{"notAField": 1}' WHERE resource_id = $1`
	if _, err := f.pool.Exec(t.Context(), corrupt, f.resourceID); err != nil {
		t.Fatal(err)
	}

	wantServerFailure(t, scaleResource(t, f, 2))
}

func TestScaleResourceWritesTheReplicasIntoTheDesiredSpec(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := createTestDeployment(t, f, sameRegionSpec); err != nil {
		t.Fatalf("create deployment: %v", err)
	}

	const scaled = 4
	f.finishRollouts(t)
	if err := scaleResource(t, f, scaled); err != nil {
		t.Fatalf("scale: %v", err)
	}
	replicas := desiredPayload(t, f).AppSpec.ServiceSpec.Resources.Replicas
	if replicas.Min != scaled || replicas.Max != scaled {
		t.Fatalf("desired replicas = %+v, want %d-%d", replicas, scaled, scaled)
	}
}

func TestScaleResourceKeepsTheRouteOfTheDeployment(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		domain   string
		wantHost string
	}{
		"with a domain":    {domain: testDomain, wantHost: testDomain},
		"without a domain": {},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newDeployFixture(t)
			if tc.domain != "" {
				f.addDomain(t, tc.domain)
			}
			if _, err := createTestDeployment(t, f, sameRegionSpec); err != nil {
				t.Fatalf("create deployment: %v", err)
			}
			f.finishRollouts(t)
			if err := scaleResource(t, f, 2); err != nil {
				t.Fatalf("scale: %v", err)
			}

			routing := desiredPayload(t, f).AppSpec.ServiceSpec.Routing
			host := ""
			if routing != nil {
				host = routing.HostName
			}
			if host != tc.wantHost {
				t.Fatalf("routed hostname = %q, want %q", host, tc.wantHost)
			}
		})
	}
}

func TestScaleResourceKeepsTheWorkspaceOrganization(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := createTestDeployment(t, f, sameRegionSpec); err != nil {
		t.Fatalf("create deployment: %v", err)
	}

	const scaled = 2
	f.finishRollouts(t)
	if err := scaleResource(t, f, scaled); err != nil {
		t.Fatalf("scale: %v", err)
	}
	want := f.organizationID(t)
	if got := desiredPayload(t, f).AppSpec.OrganizationID; got != want {
		t.Errorf("organization = %q after a scale, want the workspace's %s", got, want)
	}
}

func (f *deployFixture) deployToProductionAndStaging(t *testing.T) uuid.UUID {
	t.Helper()
	stagingID := f.addStagingEnvironment(t)

	if _, err := createTestDeployment(t, f, sameRegionSpec); err != nil {
		t.Fatalf("deploy production: %v", err)
	}
	if _, err := deployServiceIn(t, f, imageService(), stagingID); err != nil {
		t.Fatalf("deploy staging: %v", err)
	}
	return stagingID
}

func (f *deployFixture) activeDeployment(t *testing.T, environmentID uuid.UUID) liveDeployment {
	t.Helper()
	deployments := f.activeDeployments(t, environmentID)
	if len(deployments) != 1 {
		t.Fatalf("environment %s has %d active deployments, want 1", environmentID, len(deployments))
	}
	return deployments[0]
}

func TestScaleResourceScalesOnlyTheRequestedEnvironment(t *testing.T) {
	t.Parallel()
	for _, scaledName := range []string{statusProduction, stagingName} {
		t.Run(scaledName, func(t *testing.T) {
			f := newDeployFixture(t)
			stagingID := f.deployToProductionAndStaging(t)
			scaledID, otherID := f.envID, stagingID
			if scaledName == stagingName {
				scaledID, otherID = stagingID, f.envID
			}
			untouched := f.activeDeployment(t, otherID)
			otherConfig := testResourceConfiguration(t, f.queries, f.resourceID, otherID)
			scaledBefore := testResourceConfiguration(t, f.queries, f.resourceID, scaledID)

			const scaled = 3
			f.finishRollouts(t)
			if err := scaleResourceIn(t, f, scaledID, scaled); err != nil {
				t.Fatalf("scale: %v", err)
			}
			if got := f.activeDeployment(t, scaledID).Replicas; got != scaled {
				t.Errorf("%s replicas = %d after the scale, want %d", scaledName, got, scaled)
			}
			if after := testResourceConfiguration(
				t,
				f.queries,
				f.resourceID,
				otherID,
			); !reflect.DeepEqual(
				after,
				otherConfig,
			) {
				t.Fatal("scaling changed another environment's desired configuration")
			}
			selected := testResourceConfiguration(t, f.queries, f.resourceID, scaledID)
			if selected.Revision <= scaledBefore.Revision {
				t.Fatal("scaling did not advance selected configuration revision")
			}
			desired, err := converter.DeserializeResourceSpec(selected.Spec, genDb.ResourceTypeService)
			if err != nil {
				t.Fatal(err)
			}
			if target := desired.GetService().GetRegions()[testRegion]; target.GetMinReplicas() != scaled ||
				target.GetMaxReplicas() != scaled {
				t.Fatalf("desired replicas after scaling = %v, want %d", target, scaled)
			}
			other := f.activeDeployment(t, otherID)
			if other.ID != untouched.ID || other.Replicas != untouched.Replicas {
				t.Errorf("the other environment's deployment changed from %s (%d replicas) to %s (%d replicas)",
					untouched.ID, untouched.Replicas, other.ID, other.Replicas)
			}
			var recorded string
			latest := `SELECT data->>$2 FROM audit_log WHERE action = $1 ORDER BY seq DESC LIMIT 1`
			row := f.pool.QueryRow(context.Background(), latest, audit.ResourceScaled, events.FieldEnvironmentID)
			if err := row.Scan(&recorded); err != nil {
				t.Fatalf("read the scaled event: %v", err)
			}
			if recorded != scaledID.String() {
				t.Errorf("scaled event names environment %q, want %s", recorded, scaledID)
			}
		})
	}
}

func TestScaleResourceRefusesAnEnvironmentWithoutADeployment(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	stagingID := f.addStagingEnvironment(t)
	if _, err := createTestDeployment(t, f, sameRegionSpec); err != nil {
		t.Fatalf("deploy production: %v", err)
	}
	production := f.activeDeployment(t, f.envID)

	err := scaleResourceIn(t, f, stagingID, 2)
	wantCode(t, err, connect.CodeNotFound)
	if got := f.activeDeployment(t, f.envID); got.ID != production.ID {
		t.Fatalf("production deployment = %s after scaling staging, want %s", got.ID, production.ID)
	}
}

func TestScaleResourceRefusesAnEnvironmentOfAnotherWorkspace(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	if _, err := createTestDeployment(t, f, sameRegionSpec); err != nil {
		t.Fatalf("deploy production: %v", err)
	}
	foreignID := f.tenant.defaultEnvironment(t, f.tenant.workspace(t, "other"))

	err := scaleResourceIn(t, f, foreignID, 2)
	wantCode(t, err, connect.CodeNotFound)
	if n := f.count(t, `SELECT count(*) FROM deployments WHERE resource_id = $1`); n != 1 {
		t.Fatalf("%d deployments after a refused scale, want 1", n)
	}
}

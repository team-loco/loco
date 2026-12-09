package service

import (
	"reflect"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func restartResource(t *testing.T, f *deployFixture, environmentID uuid.UUID, region string, scope genDb.Scope) error {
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
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{Scopes: []genDb.EntityScope{
		{EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: scope},
	}})
	var requestedRegion *string
	if region != "" {
		requestedRegion = &region
	}
	_, err := server.RestartResource(ctx, &resourcev1.RestartResourceRequest{
		ResourceId: f.resourceID.String(), EnvironmentId: environmentID.String(), Region: requestedRegion,
	})
	return err
}

func TestRestartResourcePreservesSpecsAndTargetsOnlyTheRequestedPlacements(t *testing.T) {
	t.Parallel()
	for _, region := range []string{"", testRegion} {
		t.Run("region="+region, func(t *testing.T) {
			f := newDeployFixture(t)
			stagingID := f.deployToProductionAndStaging(t)
			f.addRegionCluster(t)
			f.finishRollouts(t)
			seedDeployment(t, f, domainsTwoRegionSpec)
			_, err := deployRequest(t, f, &deploymentv1.CreateDeploymentRequest{
				ResourceId:    f.resourceID.String(),
				EnvironmentId: f.envID.String(),
				Regions:       []string{statusSecondRegion},
				Spec: &deploymentv1.DeploymentSpec{
					Spec: &deploymentv1.DeploymentSpec_Service{Service: imageService()},
				},
			})
			if err != nil {
				t.Fatal(err)
			}

			f.finishRollouts(t)
			var placements []genDb.Placement
			for _, environmentID := range []uuid.UUID{f.envID, stagingID} {
				rows, err := f.queries.ListResourceEnvironmentPlacements(
					t.Context(),
					genDb.ListResourceEnvironmentPlacementsParams{
						ResourceID: f.resourceID, EnvironmentID: environmentID,
					},
				)
				if err != nil {
					t.Fatal(err)
				}
				placements = append(placements, rows...)
			}
			beforeCount := f.count(t, `SELECT count(*) FROM deployments WHERE resource_id = $1`)

			if err := restartResource(t, f, f.envID, region, genDb.ScopeWrite); err != nil {
				t.Fatal(err)
			}
			for _, before := range placements {
				after, err := f.queries.GetResourceEnvironmentPlacement(
					t.Context(),
					genDb.GetResourceEnvironmentPlacementParams{EnvironmentID: before.EnvironmentID,
						ResourceID: f.resourceID, ClusterID: before.ClusterID,
					},
				)
				if err != nil {
					t.Fatal(err)
				}
				wantRevision := before.DesiredRevision
				restarted := before.EnvironmentID == f.envID && (region == "" || before.Region == region)
				if restarted {
					wantRevision++
				}
				beforePayload, decodeErr := decodePlacement(before)
				if decodeErr != nil {
					t.Fatal(decodeErr)
				}
				afterPayload, decodeErr := decodePlacement(after)
				if decodeErr != nil {
					t.Fatal(decodeErr)
				}
				if restarted {
					restartTime, parseErr := time.Parse(time.RFC3339Nano, afterPayload.AppSpec.RestartedAt)
					if parseErr != nil || !restartTime.Equal(*after.RestartedAt) {
						t.Fatalf("stored restart time = %q (%v)", afterPayload.AppSpec.RestartedAt, parseErr)
					}
					afterPayload.AppSpec.RestartedAt = beforePayload.AppSpec.RestartedAt
				}
				if after.DesiredRevision != wantRevision {
					t.Fatalf("placement revision = %d, want %d", after.DesiredRevision, wantRevision)
				}
				if *after.DeploymentID != *before.DeploymentID {
					t.Fatalf("restart changed deployment from %v to %v", before.DeploymentID, after.DeploymentID)
				}
				if !reflect.DeepEqual(afterPayload, beforePayload) {
					t.Fatalf("restart changed application beyond its restart time: before=%v after=%v",
						beforePayload, afterPayload)
				}
				if (after.RestartedAt != nil) != restarted {
					t.Fatalf("placement %s restarted at %v, restarted = %v", before.ID, after.RestartedAt, restarted)
				}
			}
			if n := f.count(t, `SELECT count(*) FROM deployments WHERE resource_id = $1`); n != beforeCount {
				t.Fatalf("restart created a deployment: count = %d", n)
			}
			for _, deployment := range f.activeDeployments(t, f.envID) {
				want := genDb.DeploymentStatusRunning
				if region == "" || deployment.Region == region {
					want = genDb.DeploymentStatusDeploying
				}
				if deployment.Status != want {
					t.Fatalf("region %s status = %s, want %s", deployment.Region, deployment.Status, want)
				}
			}
			var eventEnvironment string
			var indexedEnvironment uuid.UUID
			eventQuery := `SELECT environment_id, data->>$2 FROM audit_log WHERE action = $1`
			row := f.pool.QueryRow(t.Context(), eventQuery, audit.ResourceRestarted, events.FieldEnvironmentID)
			if err := row.Scan(&indexedEnvironment, &eventEnvironment); err != nil {
				t.Fatal(err)
			}
			if indexedEnvironment != f.envID || eventEnvironment != f.envID.String() {
				t.Fatalf("restart event environment = %s (indexed %s), want %s",
					eventEnvironment, indexedEnvironment, f.envID)
			}
		})
	}
}

func TestRestartResourceRejectsInvalidTargetsAndReadScope(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	stagingID := f.addStagingEnvironment(t)
	if _, err := createTestDeployment(t, f, sameRegionSpec); err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	wantCode(t, restartResource(t, f, f.envID, "", genDb.ScopeRead), connect.CodePermissionDenied)
	wantCode(t, restartResource(t, f, uuid.Nil, "", genDb.ScopeWrite), connect.CodeNotFound)
	wantCode(t, restartResource(t, f, stagingID, "", genDb.ScopeWrite), connect.CodeNotFound)
	wantCode(t, restartResource(t, f, f.envID, "missing", genDb.ScopeWrite), connect.CodeInvalidArgument)
	if n := f.count(
		t,
		`SELECT count(*) FROM audit_log WHERE target_id = $1 AND action = 'resource.restarted'`,
	); n != 0 {
		t.Fatalf("rejected restarts recorded %d events", n)
	}
}

func TestDeployAfterARestartKeepsTheRestartTime(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	deploy := func() {
		t.Helper()
		if _, err := createTestDeployment(t, f, sameRegionSpec); err != nil {
			t.Fatal(err)
		}
		f.finishRollouts(t)
	}
	deploy()
	if err := restartResource(t, f, f.envID, "", genDb.ScopeWrite); err != nil {
		t.Fatal(err)
	}
	restarted := f.placement(t, f.clusterID)
	deploy()
	after := f.placement(t, f.clusterID)
	if *after.DeploymentID == *restarted.DeploymentID {
		t.Fatal("the deploy kept the restarted deployment")
	}
	if after.RestartedAt == nil || !after.RestartedAt.Equal(*restarted.RestartedAt) {
		t.Fatalf("restart time after the deploy = %v, want %v", after.RestartedAt, restarted.RestartedAt)
	}
	stored, err := decodePlacement(after)
	if err != nil {
		t.Fatal(err)
	}
	if stored.AppSpec.RestartedAt != restarted.RestartedAt.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("stored restart time = %q, want %v", stored.AppSpec.RestartedAt, restarted.RestartedAt)
	}
	server := NewAgentServer(f.pool, f.queries, nil, nil, newTestKeyProvider(t, "k1"), testHeartbeatInterval,
		testAgentConfig())
	sent := f.sendPending(t, server)
	if len(sent) != 1 {
		t.Fatalf("sent %d messages, want one Apply", len(sent))
	}
	payload, err := decodePlacement(genDb.Placement{ID: after.ID, DesiredSpec: sent[0].GetApply().GetApplication()})
	if err != nil {
		t.Fatal(err)
	}
	if payload.AppSpec.RestartedAt != stored.AppSpec.RestartedAt {
		t.Fatalf("sent restart time = %q, stored %q", payload.AppSpec.RestartedAt, stored.AppSpec.RestartedAt)
	}
}

func TestCancelAndConfigRewriteKeepTheStoredRestartTime(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	first, err := createTestDeployment(t, f, sameRegionSpec)
	if err != nil {
		t.Fatal(err)
	}
	f.finishRollouts(t)
	if err = restartResource(t, f, f.envID, "", genDb.ScopeWrite); err != nil {
		t.Fatal(err)
	}
	restarted := f.placement(t, f.clusterID)
	want := restarted.RestartedAt.UTC().Format(time.RFC3339Nano)
	assertStoredAndSent := func() {
		t.Helper()
		payload, decodeErr := decodePlacement(f.placement(t, f.clusterID))
		if decodeErr != nil {
			t.Fatal(decodeErr)
		}
		if payload.AppSpec.RestartedAt != want {
			t.Fatalf("stored restart time = %q, want %q", payload.AppSpec.RestartedAt, want)
		}
		messages := f.sendPending(t, f.agentServer())
		if len(messages) != 1 {
			t.Fatalf("pending messages = %d, want one Apply", len(messages))
		}
		sent, decodeErr := decodePlacement(genDb.Placement{DesiredSpec: messages[0].GetApply().GetApplication()})
		if decodeErr != nil {
			t.Fatal(decodeErr)
		}
		if sent.AppSpec.RestartedAt != want {
			t.Fatalf("sent restart time = %q, want %q", sent.AppSpec.RestartedAt, want)
		}
	}
	assertStoredAndSent()
	// A stored timestamp with trailing fractional zeros must retain its canonical wire value.
	fixed := time.Date(2026, time.January, 2, 3, 4, 5, 123450000, time.UTC)
	want = "2026-01-02T03:04:05.12345Z"
	if _, err = f.pool.Exec(
		t.Context(),
		`UPDATE placements SET restarted_at=$2,
 desired_spec=jsonb_set(desired_spec,'{app_spec,restartedAt}',to_jsonb($3::text)) WHERE id=$1`,
		restarted.ID, fixed, want,
	); err != nil {
		t.Fatal(err)
	}
	assertStoredAndSent()
	second, err := deployService(t, f, imageService())
	if err != nil {
		t.Fatal(err)
	}
	assertStoredAndSent()
	if err = f.cancelDeployment(t, second.GetDeploymentId()); err != nil {
		t.Fatal(err)
	}
	if got := f.placement(t, f.clusterID); got.DeploymentID.String() != first.GetDeploymentId() {
		t.Fatalf("cancel restored %v", got.DeploymentID)
	}
	assertStoredAndSent()
	if err = newDomainClient(t, f).add(testDomain); err != nil {
		t.Fatal(err)
	}
	assertStoredAndSent()
}

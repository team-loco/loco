package service

import (
	"context"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
)

// deploymentEventTypes are the types observeDeploymentEvents records for its deployment.
var deploymentEventTypes = []string{events.BuildStarted, events.DeploymentReady, events.ResourceDegraded}

// observeDeploymentEvents deploys a build on the fixture's resource and records the deployment's events as
// the platform does: a ready event naming the deployment, a degraded event naming it beside a resource
// subject, and a build event naming only the build. A second deployment of another build has events of the
// same kinds. It returns the first deployment's ID.
func observeDeploymentEvents(t *testing.T, f *scopedAuditFixture) uuid.UUID {
	t.Helper()
	principal, _ := reqctx.PrincipalFrom(f.owner)
	env, err := f.queries.CreateEnvironment(t.Context(), genDb.CreateEnvironmentParams{
		ID: uuid.Must(
			uuid.NewV7(),
		),
		WorkspaceID: f.workspaceID,
		Slug:        defaultEnvironmentName,
		Name:        defaultEnvironmentName,
		CreatedBy:   principal.Entity.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	envID := env.ID
	auditID := dbtest.AuditRecord(t, f.pool, audit.DeploymentRequested)
	var deployed [2]uuid.UUID
	for i := range deployed {
		buildID := uuid.New()
		if _, err := f.pool.Exec(t.Context(), `INSERT INTO builds
  (id,resource_id,status,source_type,source_key,source_size,
   dockerfile_path,image_repository,platform,requested_by_audit_id)
  VALUES($1,$2,'queued','upload',$1::uuid::text,10,'Dockerfile','registry.test/app','linux/amd64',$3)`,
			buildID, f.resourceID, auditID); err != nil {
			t.Fatal(err)
		}
		if err := f.pool.QueryRow(t.Context(), `
INSERT INTO deployment_requests (resource_id, environment_id, spec, spec_version, trigger,
    requested_by_audit_id, build_id) VALUES ($1, $2, jsonb_build_object('build', jsonb_build_object('buildId',
    $3::text)), 1, 'deploy', $4, $3::uuid)
RETURNING id`, f.resourceID, envID, buildID, auditID).Scan(&deployed[i]); err != nil {
			t.Fatal(err)
		}
		for _, ev := range []events.Observation{
			{
				Type: events.DeploymentReady, DeploymentID: &deployed[i],
				SubjectType: events.SubjectDeployment, SubjectID: &deployed[i],
			},
			{
				Type: events.ResourceDegraded, DeploymentID: &deployed[i],
				SubjectType: events.SubjectResource, SubjectID: &f.resourceID,
			},
			{Type: events.BuildStarted, SubjectType: events.SubjectBuild, SubjectID: &buildID},
		} {
			ev.ResourceID = &f.resourceID
			if err := events.Observe(f.owner, f.queries, ev); err != nil {
				t.Fatal(err)
			}
		}
	}
	return deployed[0]
}

func sortedEventTypes(list []*eventv1.Event) []string {
	types := eventTypes(list)
	slices.Sort(types)
	return types
}

func TestListEventsFiltersByDeployment(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	deploymentID := observeDeploymentEvents(t, f)
	reader := scopedPrincipal(t, genDb.EntityTypeResource, f.resourceID, genDb.ScopeRead)
	resp, err := f.events.ListEvents(reader, &eventv1.ListEventsRequest{
		OrgId: f.orgID, ResourceId: f.resourceID.String(), DeploymentId: deploymentID.String(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := sortedEventTypes(resp.GetEvents()); !slices.Equal(got, deploymentEventTypes) {
		t.Fatalf("event types=%v, want %v", got, deploymentEventTypes)
	}

	_, err = f.events.ListEvents(
		scopedPrincipal(t, genDb.EntityTypeResource, f.otherResourceID, genDb.ScopeRead),
		&eventv1.ListEventsRequest{
			OrgId: f.orgID, ResourceId: f.resourceID.String(), DeploymentId: deploymentID.String(),
		},
	)
	if codeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("reader of a sibling resource=%v, want permission denied", err)
	}

	resp, err = f.events.ListEvents(
		scopedPrincipal(t, genDb.EntityTypeResource, f.otherResourceID, genDb.ScopeRead),
		&eventv1.ListEventsRequest{
			OrgId: f.orgID, ResourceId: f.otherResourceID.String(), DeploymentId: deploymentID.String(),
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.GetEvents()) != 0 {
		t.Fatalf("sibling resource sees %d events of the deployment", len(resp.GetEvents()))
	}
}

func TestStreamEventsFiltersByDeployment(t *testing.T) {
	t.Parallel()
	f := newScopedAuditFixture(t)
	f.events.poll = time.Millisecond
	deploymentID := observeDeploymentEvents(t, f)
	publishEvents(t, f.pool)
	principal, _ := reqctx.PrincipalFrom(scopedPrincipal(t, genDb.EntityTypeResource, f.resourceID, genDb.ScopeRead))
	client := testEventClient(t, f.events, eventPrincipalInjector{principal}.Interceptor)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	stream, err := client.StreamEvents(ctx, &eventv1.StreamEventsRequest{
		OrgId: f.orgID, ResourceId: f.resourceID.String(), DeploymentId: deploymentID.String(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	batch, err := stream.Receive()
	if err != nil {
		t.Fatal(err)
	}
	if got := sortedEventTypes(batch.GetEvents()); !slices.Equal(got, deploymentEventTypes) {
		t.Fatalf("stream event types=%v, want %v", got, deploymentEventTypes)
	}
}

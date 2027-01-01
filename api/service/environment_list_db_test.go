package service

import (
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	environmentv1 "github.com/team-loco/loco/gen/go/loco/environment/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func TestResourceReaderListsTheEnvironmentsOfTheirResourcesWorkspace(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	workspaceID := f.workspaceID(t)
	otherResource := f.tenant.resource(t, f.tenant.workspace(t, "other"), "elsewhere", &resourcev1.ServiceSpec{})
	server := NewEnvironmentServer(f.pool, f.queries, testKeys("k1"), limits.Defaults(), nil, nil)
	list := func(scopes []genDb.EntityScope) ([]*environmentv1.Environment, error) {
		ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{Scopes: scopes})
		resp, listErr := server.ListEnvironments(ctx, &environmentv1.ListEnvironmentsRequest{
			WorkspaceId: workspaceID.String(),
		})
		return resp.GetEnvironments(), listErr
	}
	readResource := func(id uuid.UUID) []genDb.EntityScope {
		return []genDb.EntityScope{{EntityType: genDb.EntityTypeResource, EntityID: id, Scope: genDb.ScopeRead}}
	}

	envs, err := list(readResource(f.resourceID))
	if err != nil {
		t.Fatalf("resource reader: %v", err)
	}
	if len(envs) != 1 {
		t.Fatalf("resource reader environments = %v, want one", envs)
	}
	env := envs[0]
	if env.GetId() != f.envID.String() || env.GetWorkspaceId() != workspaceID.String() || env.GetSlug() == "" {
		t.Fatalf("resource reader got %+v, want id, workspace and name", env)
	}
	if env.Description != nil || env.GetCreatedBy() != "" || env.GetCreatedAt() != nil ||
		env.GetUpdatedAt() != nil || env.GetRevision() != 0 {
		t.Fatalf("resource reader got environment details: %+v", env)
	}

	envs, err = list(f.workspaceReadScopes(t))
	if err != nil || len(envs) != 1 || envs[0].GetCreatedBy() == "" || envs[0].GetCreatedAt() == nil {
		t.Fatalf("workspace reader got %v (%v), want the full environment", envs, err)
	}

	for name, scopes := range map[string][]genDb.EntityScope{
		"no grants":                       nil,
		"grant in another workspace only": readResource(otherResource),
	} {
		if _, err := list(scopes); connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Errorf("%s: error = %v, want permission denied", name, err)
		}
	}
}

func TestListEnvironmentsReportsWhetherDeleteWouldSucceed(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	server := NewEnvironmentServer(f.pool, f.queries, testKeys("k1"), limits.Defaults(), nil, nil)
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{Scopes: f.workspaceReadScopes(t)})
	listed := func() *environmentv1.Environment {
		resp, err := server.ListEnvironments(ctx, &environmentv1.ListEnvironmentsRequest{
			WorkspaceId: f.workspaceID(t).String(),
		})
		if err != nil || len(resp.GetEnvironments()) != 1 {
			t.Fatalf("list = %v (%v), want one environment", resp.GetEnvironments(), err)
		}
		return resp.GetEnvironments()[0]
	}

	got := func() *environmentv1.Environment {
		resp, err := server.GetEnvironment(ctx, &environmentv1.GetEnvironmentRequest{EnvironmentId: f.envID.String()})
		if err != nil {
			t.Fatal(err)
		}
		return resp.GetEnvironment()
	}

	for _, env := range []*environmentv1.Environment{listed(), got()} {
		if !env.GetDeletable() || env.GetDeployedResourceCount() != 0 {
			t.Fatalf("empty environment = %+v, want deletable with no resources", env)
		}
	}

	if _, err := f.queries.CreateDeployment(t.Context(), f.paramsFor(f.clusterID).CreateDeploymentParams); err != nil {
		t.Fatal(err)
	}
	for _, env := range []*environmentv1.Environment{listed(), got()} {
		if env.GetDeletable() || env.GetDeployedResourceCount() != 1 {
			t.Fatalf("deployed environment = %+v, want not deletable with one resource", env)
		}
	}
}

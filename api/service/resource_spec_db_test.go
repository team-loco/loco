package service

import (
	"context"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func TestGetResourceFailsOnCorruptSpec(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := context.Background()
	var workspaceID uuid.UUID
	if err := f.pool.QueryRow(ctx, `SELECT workspace_id FROM resources WHERE id = $1`, f.resourceID).
		Scan(&workspaceID); err != nil {
		t.Fatalf("workspace: %v", err)
	}
	corrupt := `UPDATE resource_environments SET spec = '{"regions": 7}' WHERE resource_id = $1 AND environment_id = $2`
	if _, err := f.pool.Exec(ctx, corrupt, f.resourceID, f.envID); err != nil {
		t.Fatalf("corrupt spec: %v", err)
	}
	scopes := []genDb.EntityScope{
		{EntityType: genDb.EntityTypeWorkspace, EntityID: workspaceID, Scope: genDb.ScopeRead},
	}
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
	ctx = reqctx.WithPrincipal(ctx, reqctx.Principal{UserID: f.userID, Scopes: scopes})
	req := &resourcev1.GetResourceRequest{
		Key: &resourcev1.GetResourceRequest_ResourceId{ResourceId: f.resourceID.String()},
	}
	_, err := server.GetResource(ctx, req)
	wantServerFailure(t, err)
}

func TestCreateResourceRejectsNonServiceType(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	ctx := context.Background()
	var workspaceID uuid.UUID
	if err := f.pool.QueryRow(ctx, `SELECT workspace_id FROM resources WHERE id = $1`, f.resourceID).
		Scan(&workspaceID); err != nil {
		t.Fatalf("workspace: %v", err)
	}
	scopes := []genDb.EntityScope{
		{EntityType: genDb.EntityTypeWorkspace, EntityID: workspaceID, Scope: genDb.ScopeWrite},
		{EntityType: genDb.EntityTypeWorkspace, EntityID: workspaceID, Scope: genDb.ScopeRead},
	}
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
	ctx = reqctx.WithPrincipal(ctx, reqctx.Principal{UserID: f.userID, Scopes: scopes})
	service := &resourcev1.ResourceSpec_Service{Service: &resourcev1.ServiceSpec{}}
	spec := &resourcev1.ResourceSpec{Spec: service}
	req := &resourcev1.CreateResourceRequest{
		WorkspaceId: workspaceID.String(), EnvironmentId: f.envID.String(),
		Name: "db",
		Type: resourcev1.ResourceType_RESOURCE_TYPE_DATABASE,
		Spec: spec,
	}
	_, err := server.CreateResource(ctx, req)
	wantCode(t, err, connect.CodeInvalidArgument)
}

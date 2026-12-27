package service

import (
	"testing"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	"github.com/team-loco/loco/api/db/dbtest"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	tokenv1 "github.com/team-loco/loco/gen/go/loco/token/v1"
	userv1 "github.com/team-loco/loco/gen/go/loco/user/v1"
)

func TestGetResourceReportsDatabaseFailure(t *testing.T) {
	t.Parallel()
	pool := dbtest.ClosedPool(t)
	server := NewResourceServer(
		pool,
		genDb.New(pool),
		testServiceDefaults(),
		testClusterSilentAfter,
		limits.Defaults(),
		nil,
		nil,
		nil,
		nil,
	)
	scopes := []genDb.EntityScope{{EntityType: genDb.EntityTypeSystem, EntityID: uuid.Nil, Scope: genDb.ScopeRead}}
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{Scopes: scopes})
	_, err := server.GetResource(ctx, &resourcev1.GetResourceRequest{
		Key: &resourcev1.GetResourceRequest_ResourceId{ResourceId: uuid.NewString()},
	})
	if err == nil || connect.CodeOf(err) == connect.CodeNotFound {
		t.Fatalf("GetResource on a closed pool: got %v, want a database error that is not NotFound", err)
	}
}

func TestCheckPermissionReportsDatabaseFailure(t *testing.T) {
	t.Parallel()
	pool := dbtest.ClosedPool(t)
	server := NewTokenServer(pool, genDb.New(pool), nil, limits.Defaults())
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{Scopes: []genDb.EntityScope{}})
	resp, err := server.CheckPermission(ctx, &tokenv1.CheckPermissionRequest{
		EntityType: tokenv1.EntityType_ENTITY_TYPE_RESOURCE,
		EntityId:   uuid.NewString(),
		Scope:      tokenv1.Scope_SCOPE_READ,
	})
	if err == nil {
		t.Fatalf("CheckPermission on a closed pool: got allowed=%v, want the database error", resp.GetAllowed())
	}
}

func TestGetUserByEmailReportsDatabaseFailure(t *testing.T) {
	t.Parallel()
	pool := dbtest.ClosedPool(t)
	server := NewUserServer(pool, genDb.New(pool), nil, configv1.DeploymentMode_DEPLOYMENT_MODE_SELF_HOSTED)
	scopes := []genDb.EntityScope{{EntityType: genDb.EntityTypeSystem, EntityID: uuid.Nil, Scope: genDb.ScopeRead}}
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{Scopes: scopes})
	_, err := server.GetUser(ctx, &userv1.GetUserRequest{Key: &userv1.GetUserRequest_Email{Email: "a@example.com"}})
	if err == nil || connect.CodeOf(err) == connect.CodeNotFound {
		t.Fatalf("GetUser by email on a closed pool: got %v, want a database error that is not NotFound", err)
	}
}

func TestSetUserStatusByEmailReportsDatabaseFailure(t *testing.T) {
	t.Parallel()
	pool := dbtest.ClosedPool(t)
	server := NewUserServer(pool, genDb.New(pool), nil, configv1.DeploymentMode_DEPLOYMENT_MODE_SELF_HOSTED)
	scopes := []genDb.EntityScope{{EntityType: genDb.EntityTypeSystem, EntityID: uuid.Nil, Scope: genDb.ScopeAdmin}}
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{Scopes: scopes, Method: genDb.DeploymentMethodCli})
	_, err := server.SetUserStatus(ctx, &adminv1.SetUserStatusRequest{
		Key:    &adminv1.SetUserStatusRequest_Email{Email: "a@example.com"},
		Status: userv1.UserStatus_USER_STATUS_SUSPENDED,
	})
	if err == nil || connect.CodeOf(err) == connect.CodeNotFound ||
		connect.CodeOf(err) == connect.CodePermissionDenied {
		t.Fatalf("SetUserStatus by email on a closed pool: got %v, want a database error that is not NotFound", err)
	}
}

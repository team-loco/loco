package service

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/google/uuid"
	"github.com/team-loco/loco/api/auth"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/interceptor"
	"github.com/team-loco/loco/api/limits"
	tokenv1 "github.com/team-loco/loco/gen/go/loco/token/v1"
	"github.com/team-loco/loco/gen/go/loco/token/v1/tokenv1connect"
)

func TestCheckPermissionAnswersForTheCaller(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	resolver := openResolver(t, f.pool)
	userID := signUp(t, resolver, "reader", "reader@example.test")
	foreignID := signUp(t, resolver, "another-reader", "other@example.test")
	var workspaceID uuid.UUID
	if workspaceErr := f.pool.QueryRow(t.Context(), "SELECT workspace_id FROM resources WHERE id = $1", f.resourceID).
		Scan(&workspaceID); workspaceErr != nil {
		t.Fatalf("workspace: %v", workspaceErr)
	}
	grant := genDb.AddUserScopeParams{
		UserID:     userID,
		EntityType: genDb.EntityTypeWorkspace,
		EntityID:   workspaceID,
		Scope:      genDb.ScopeRead,
	}
	if grantErr := f.queries.AddUserScope(t.Context(), grant); grantErr != nil {
		t.Fatalf("grant read: %v", grantErr)
	}
	machine := testMachine(f.queries)
	authInterceptor := interceptor.NewAuthInterceptor(
		machine, auth.StreamConfig{Interval: time.Minute, Timeout: time.Second},
	)
	service := NewTokenServer(f.pool, f.queries, machine, limits.Defaults())
	serverInterceptor := authInterceptor.Interceptor()
	rpcServer := connect.NewServer(serverInterceptor)
	tokenv1connect.RegisterTokenServiceHandler(rpcServer, service)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, rpcServer)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	transport := connecthttp.NewTransport(server.Client(), server.URL)
	connectClient := connect.NewClient(transport)
	client := tokenv1connect.NewTokenServiceClient(connectClient)
	token, _, err := machine.IssueWebSession(t.Context(), userID, netip.Addr{}, "")
	if err != nil {
		t.Fatalf("issue session: %v", err)
	}
	check := func(bearer string, id uuid.UUID, scope tokenv1.Scope) (bool, error) {
		t.Helper()
		message := &tokenv1.CheckPermissionRequest{
			EntityType: tokenv1.EntityType_ENTITY_TYPE_WORKSPACE,
			EntityId:   id.String(),
			Scope:      scope,
		}
		ctx, info := connect.NewClientContext(t.Context())
		info.RequestHeader().Set("Authorization", "Bearer "+bearer)
		response, callErr := client.CheckPermission(ctx, message)
		if callErr != nil {
			return false, callErr
		}
		return response.GetAllowed(), nil
	}
	for _, test := range []struct {
		name    string
		id      uuid.UUID
		scope   tokenv1.Scope
		allowed bool
	}{
		{name: "workspace read", id: workspaceID, scope: tokenv1.Scope_SCOPE_READ, allowed: true},
		{name: "workspace write", id: workspaceID, scope: tokenv1.Scope_SCOPE_WRITE},
		{name: "other workspace", id: uuid.New(), scope: tokenv1.Scope_SCOPE_READ},
	} {
		t.Run(test.name, func(t *testing.T) {
			allowed, callErr := check(token, test.id, test.scope)
			if callErr != nil || allowed != test.allowed {
				t.Fatalf("permission = %t, %v; want %t", allowed, callErr, test.allowed)
			}
		})
	}
	entity := genDb.Entity{Type: genDb.EntityTypeWorkspace, ID: workspaceID}
	scopes := []genDb.EntityScope{{EntityType: entity.Type, EntityID: entity.ID, Scope: genDb.ScopeRead}}
	apiToken, _, err := machine.Issue(t.Context(), "permission-reader", userID, entity, scopes, time.Hour)
	if err != nil {
		t.Fatalf("issue API token: %v", err)
	}
	if allowed, checkErr := check(apiToken, workspaceID, tokenv1.Scope_SCOPE_READ); checkErr != nil || !allowed {
		t.Fatalf("API token self-check = %t, %v; want true", allowed, checkErr)
	}
	foreign, _, err := machine.IssueWebSession(t.Context(), foreignID, netip.Addr{}, "")
	if err != nil {
		t.Fatalf("issue another user's session: %v", err)
	}
	if allowed, err := check(foreign, workspaceID, tokenv1.Scope_SCOPE_READ); err != nil || allowed {
		t.Fatalf("another user = %t, %v; want false", allowed, err)
	}
	remove := genDb.RemoveUserScopeParams{
		UserID:     userID,
		EntityType: grant.EntityType,
		EntityID:   workspaceID,
		Scope:      grant.Scope,
	}
	if err := f.queries.RemoveUserScope(t.Context(), remove); err != nil {
		t.Fatalf("remove read: %v", err)
	}
	if allowed, err := check(token, workspaceID, tokenv1.Scope_SCOPE_READ); err != nil || allowed {
		t.Fatalf("removed scope = %t, %v; want false", allowed, err)
	}
}

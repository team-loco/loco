package service

import (
	"context"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
)

type orgLookupQuerier struct {
	genDb.Querier
	orgID uuid.UUID
}

func (q orgLookupQuerier) GetOrganizationIDByWorkspaceID(_ context.Context, _ uuid.UUID) (uuid.UUID, error) {
	return q.orgID, nil
}

func TestCreateMemberRejectsScopesTheCallerDoesNotHold(t *testing.T) {
	t.Parallel()
	wsID := uuid.Must(uuid.NewV7())
	querier := orgLookupQuerier{orgID: uuid.Must(uuid.NewV7())}
	server := NewWorkspaceServer(nil, querier, limits.Defaults(), nil)

	callerScopes := []genDb.EntityScope{
		{EntityType: genDb.EntityTypeWorkspace, EntityID: wsID, Scope: genDb.ScopeRead},
		{EntityType: genDb.EntityTypeWorkspace, EntityID: wsID, Scope: genDb.ScopeWrite},
	}
	ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{Scopes: callerScopes})

	wsIDString := wsID.String()
	userID := uuid.Must(uuid.NewV7())
	userIDString := userID.String()
	req := &workspacev1.CreateMemberRequest{
		WorkspaceId: wsIDString,
		UserId:      userIDString,
		Scopes:      []string{genDb.ScopeRead, genDb.ScopeAdmin},
	}

	_, err := server.CreateMember(ctx, req)
	if code := connect.CodeOf(err); code != connect.CodePermissionDenied {
		t.Fatalf("code = %v, want PermissionDenied", code)
	}
}

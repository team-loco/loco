package service

import (
	"context"
	"testing"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/reqctx"
	secretv1 "github.com/team-loco/loco/gen/go/loco/secret/v1"
)

type environmentLookupQuerier struct {
	orgLookupQuerier
	env genDb.Environment
}

func (q environmentLookupQuerier) GetEnvironmentByID(_ context.Context, _ uuid.UUID) (genDb.Environment, error) {
	return q.env, nil
}

func (q environmentLookupQuerier) GetWorkspaceByIDQuery(
	_ context.Context,
	id uuid.UUID,
) (genDb.GetWorkspaceByIDQueryRow, error) {
	return genDb.GetWorkspaceByIDQueryRow{ID: id, OrgID: q.orgID}, nil
}

func (environmentLookupQuerier) GetOrgLimitOverrides(
	context.Context,
	uuid.UUID,
) (genDb.OrgLimitOverride, error) {
	return genDb.OrgLimitOverride{}, pgx.ErrNoRows
}

func secretAuthzContext(t *testing.T, scopes ...genDb.EntityScope) context.Context {
	t.Helper()
	entity := genDb.Entity{Type: genDb.EntityTypeUser, ID: uuid.Must(uuid.NewV7())}
	return reqctx.WithPrincipal(t.Context(), reqctx.Principal{Entity: entity, Scopes: scopes})
}

func TestSecretServiceAuthorization(t *testing.T) {
	t.Parallel()
	workspaceID := uuid.Must(uuid.NewV7())
	env := genDb.Environment{ID: uuid.Must(uuid.NewV7()), WorkspaceID: workspaceID}
	resourceID := uuid.Must(uuid.NewV7())
	envID := env.ID.String()
	querier := environmentLookupQuerier{orgLookupQuerier{orgID: uuid.Must(uuid.NewV7())}, env}
	server := NewSecretServer(nil, querier, nil, SecretConfig{}, limits.Defaults())
	read := genDb.EntityScope{EntityType: genDb.EntityTypeWorkspace, EntityID: workspaceID, Scope: genDb.ScopeRead}
	write := genDb.EntityScope{EntityType: genDb.EntityTypeWorkspace, EntityID: workspaceID, Scope: genDb.ScopeWrite}
	otherWrite := genDb.EntityScope{
		EntityType: genDb.EntityTypeWorkspace, EntityID: uuid.Must(uuid.NewV7()), Scope: genDb.ScopeWrite,
	}
	resourceWrite := genDb.EntityScope{
		EntityType: genDb.EntityTypeResource, EntityID: resourceID, Scope: genDb.ScopeWrite,
	}
	systemRead := genDb.EntityScope{EntityType: genDb.EntityTypeSystem, Scope: genDb.ScopeRead}

	tests := []struct {
		name   string
		scopes []genDb.EntityScope
		call   func(context.Context) error
		want   connect.Code
	}{
		{"set with read only", []genDb.EntityScope{read}, func(ctx context.Context) error {
			_, err := server.SetSecrets(ctx, &secretv1.SetSecretsRequest{
				EnvironmentId: envID, Values: map[string]string{"A": "1"},
			})
			return err
		}, connect.CodePermissionDenied},
		{"set on another workspace", []genDb.EntityScope{otherWrite}, func(ctx context.Context) error {
			_, err := server.SetSecrets(ctx, &secretv1.SetSecretsRequest{
				EnvironmentId: envID, Values: map[string]string{"A": "1"},
			})
			return err
		}, connect.CodeNotFound},
		{"set with workspace write", []genDb.EntityScope{write}, func(ctx context.Context) error {
			_, err := server.SetSecrets(ctx, &secretv1.SetSecretsRequest{
				EnvironmentId: envID, Values: map[string]string{"A": "1"},
			})
			return err
		}, connect.CodeInvalidArgument},
		{
			"set with a resource scope in the workspace",
			[]genDb.EntityScope{resourceWrite},
			func(ctx context.Context) error {
				_, err := server.SetSecrets(ctx, &secretv1.SetSecretsRequest{
					EnvironmentId: envID, Values: map[string]string{"A": "1"},
				})
				return err
			},
			connect.CodeNotFound,
		},
		{"delete with read only", []genDb.EntityScope{read}, func(ctx context.Context) error {
			_, err := server.DeleteSecrets(ctx, &secretv1.DeleteSecretsRequest{
				EnvironmentId: envID, Names: []string{"A"},
			})
			return err
		}, connect.CodePermissionDenied},
		{"list without read", []genDb.EntityScope{otherWrite}, func(ctx context.Context) error {
			_, err := server.ListSecrets(
				ctx,
				&secretv1.ListSecretsRequest{EnvironmentId: envID},
			)
			return err
		}, connect.CodeNotFound},
		{"rewrap with workspace write", []genDb.EntityScope{write}, func(ctx context.Context) error {
			_, err := server.RewrapEnvironmentKeys(ctx, &adminv1.RewrapEnvironmentKeysRequest{})
			return err
		}, connect.CodePermissionDenied},
		{"rewrap with system read", []genDb.EntityScope{systemRead}, func(ctx context.Context) error {
			_, err := server.RewrapEnvironmentKeys(ctx, &adminv1.RewrapEnvironmentKeysRequest{})
			return err
		}, connect.CodePermissionDenied},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.call(secretAuthzContext(t, tt.scopes...))
			if code := connect.CodeOf(err); code != tt.want {
				t.Fatalf("code = %v (%v), want %v", code, err, tt.want)
			}
		})
	}
}

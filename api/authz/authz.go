package authz

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	queries "github.com/team-loco/loco/api/gen/db"
)

var (
	ErrInsufficientPermissions = errors.New("insufficient permissions")
	ErrEntityNotFound          = errors.New("entity not found or invalid entity")
)

// DeniedError is a refused Check: the scope no grant covered. It wraps ErrInsufficientPermissions
// or ErrEntityNotFound.
type DeniedError struct {
	Required queries.EntityScope
	err      error
}

func (e *DeniedError) Error() string { return e.err.Error() }

func (e *DeniedError) Unwrap() error { return e.err }

type Authorizer struct {
	queries queries.Querier
}

func New(q queries.Querier) *Authorizer {
	return &Authorizer{queries: q}
}

// Check reports whether granted covers required, either directly, through a system scope of the
// same level or system admin for any level, or through the same scope on an organization or
// workspace that owns the entity.
// It returns a [DeniedError] wrapping [ErrEntityNotFound] when the entity does not exist or
// [ErrInsufficientPermissions] when no granted scope covers it, and the wrapped database error
// when the owner lookup fails.
func (a *Authorizer) Check(ctx context.Context, granted []queries.EntityScope, required ...queries.EntityScope) error {
	parents := make(map[queries.Entity][]queries.EntityScope)
	for _, scope := range required {
		err := a.check(ctx, granted, scope, parents)
		if errors.Is(err, ErrInsufficientPermissions) || errors.Is(err, ErrEntityNotFound) {
			return &DeniedError{Required: scope, err: err}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Intersect returns shared grants, including narrower descendants and implied organization membership.
func (a *Authorizer) Intersect(ctx context.Context, left, right []queries.EntityScope) ([]queries.EntityScope, error) {
	var common []queries.EntityScope
	parents := make(map[queries.Entity][]queries.EntityScope)
	for _, l := range left {
		for _, r := range right {
			candidates := []queries.EntityScope{l, r}
			if l.Scope != r.Scope && l.Scope != queries.ScopeMember && r.Scope != queries.ScopeMember {
				for _, scope := range []queries.EntityScope{l, r} {
					if scope.EntityType == queries.EntityTypeOrganization ||
						scope.EntityType == queries.EntityTypeSystem {
						scope.Scope = queries.ScopeMember
						candidates = append(candidates, scope)
					}
				}
			}
		candidateLoop:
			for _, candidate := range candidates {
				if slices.Contains(common, candidate) {
					continue
				}
				for _, grant := range []queries.EntityScope{l, r} {
					err := a.check(ctx, []queries.EntityScope{grant}, candidate, parents)
					if errors.Is(err, ErrInsufficientPermissions) || errors.Is(err, ErrEntityNotFound) {
						continue candidateLoop
					}
					if err != nil {
						return nil, err
					}
				}
				common = append(common, candidate)
			}
		}
	}
	return common, nil
}

func (a *Authorizer) check(
	ctx context.Context,
	granted []queries.EntityScope,
	required queries.EntityScope,
	parents map[queries.Entity][]queries.EntityScope,
) error {
	for _, scope := range granted {
		if scope.EntityType == queries.EntityTypeSystem {
			if coversSystem(scope.Scope, required.Scope) {
				return nil
			}
			continue
		}
		sameEntity := scope.EntityType == required.EntityType && scope.EntityID == required.EntityID
		if sameEntity && covers(scope.Scope, required.Scope) {
			return nil
		}
	}

	entity := queries.Entity{Type: required.EntityType, ID: required.EntityID}
	implied, ok := parents[entity]
	if !ok {
		switch required.EntityType {
		case queries.EntityTypeOrganization:
			return ErrInsufficientPermissions
		case queries.EntityTypeUser:
			return ErrInsufficientPermissions
		case queries.EntityTypeWorkspace:
			orgID, err := a.queries.GetOrganizationIDByWorkspaceID(ctx, required.EntityID)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrEntityNotFound
			}
			if err != nil {
				return fmt.Errorf("look up workspace owner: %w", err)
			}
			implied = []queries.EntityScope{
				{EntityType: queries.EntityTypeOrganization, EntityID: orgID},
			}
		case queries.EntityTypeResource:
			ids, err := a.queries.GetWorkspaceOrganizationIDByResourceID(ctx, required.EntityID)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrEntityNotFound
			}
			if err != nil {
				return fmt.Errorf("look up resource owner: %w", err)
			}
			implied = []queries.EntityScope{
				{EntityType: queries.EntityTypeOrganization, EntityID: ids.OrgID},
				{EntityType: queries.EntityTypeWorkspace, EntityID: ids.WorkspaceID},
			}
		case queries.EntityTypeSystem:
			return ErrInsufficientPermissions
		default:
			return ErrEntityNotFound
		}

		parents[entity] = implied
	}

	for _, scope := range implied {
		scope.Scope = required.Scope
		if slices.Contains(granted, scope) {
			return nil
		}
	}
	return ErrInsufficientPermissions
}

type ReadableEntities struct {
	System        bool
	Organizations []uuid.UUID
	Workspaces    []uuid.UUID
	Resources     []uuid.UUID
}

func (*Authorizer) ReadableEntities(granted []queries.EntityScope) ReadableEntities {
	var system bool
	var organizations, workspaces, resources []uuid.UUID
	for _, scope := range granted {
		if scope.EntityType == queries.EntityTypeSystem {
			system = system || coversSystem(scope.Scope, queries.ScopeRead)
			continue
		}
		if !covers(scope.Scope, queries.ScopeRead) {
			continue
		}
		switch scope.EntityType {
		case queries.EntityTypeOrganization:
			organizations = append(organizations, scope.EntityID)
		case queries.EntityTypeWorkspace:
			workspaces = append(workspaces, scope.EntityID)
		case queries.EntityTypeResource:
			resources = append(resources, scope.EntityID)
		}
	}
	return ReadableEntities{System: system, Organizations: organizations, Workspaces: workspaces, Resources: resources}
}

func (a *Authorizer) ReadableWorkspaces(
	ctx context.Context,
	granted []queries.EntityScope,
	orgID uuid.UUID,
) (bool, []uuid.UUID) {
	orgRead := queries.EntityScope{
		EntityType: queries.EntityTypeOrganization,
		EntityID:   orgID,
		Scope:      queries.ScopeRead,
	}
	if a.Check(ctx, granted, orgRead) == nil {
		return true, nil
	}
	return false, a.ReadableEntities(granted).Workspaces
}

func covers(held queries.Scope, required queries.Scope) bool {
	return held == required || required == queries.ScopeMember
}

// coversSystem is covers for a system scope: a system admin holds every scope.
func coversSystem(held queries.Scope, required queries.Scope) bool {
	return held == queries.ScopeAdmin || covers(held, required)
}

func (a *Authorizer) UserScopes(ctx context.Context, userID uuid.UUID) ([]queries.EntityScope, error) {
	rows, err := a.queries.GetUserScopes(ctx, userID)
	if err != nil {
		return nil, err
	}
	scopes := make([]queries.EntityScope, len(rows))
	for i, row := range rows {
		scopes[i] = queries.EntityScope(row)
	}
	return scopes, nil
}

func ApplyRoles(
	ctx context.Context,
	q queries.Querier,
	userID uuid.UUID,
	addScopes []queries.EntityScope,
	removeScopes []queries.EntityScope,
) error {
	for _, es := range addScopes {
		if err := q.AddUserScope(ctx, queries.AddUserScopeParams{
			UserID:     userID,
			EntityType: es.EntityType,
			EntityID:   es.EntityID,
			Scope:      es.Scope,
		}); err != nil {
			return fmt.Errorf("add user scope: %w", err)
		}
	}
	for _, es := range removeScopes {
		if err := q.RemoveUserScope(ctx, queries.RemoveUserScopeParams{
			UserID:     userID,
			EntityType: es.EntityType,
			EntityID:   es.EntityID,
			Scope:      es.Scope,
		}); err != nil {
			return fmt.Errorf("remove user scope: %w", err)
		}
	}
	return nil
}

// OrgRoleScopes lists the organization scopes a member holds in role.
func OrgRoleScopes(orgID uuid.UUID, role queries.OrgRole) []queries.EntityScope {
	scopes := []queries.Scope{queries.ScopeMember}
	if role == queries.OrgRoleAdmin {
		scopes = []queries.Scope{queries.ScopeRead, queries.ScopeWrite, queries.ScopeAdmin}
	}
	granted := make([]queries.EntityScope, len(scopes))
	for i, scope := range scopes {
		granted[i] = queries.EntityScope{EntityType: queries.EntityTypeOrganization, EntityID: orgID, Scope: scope}
	}
	return granted
}

package authz

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	queries "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
)

var (
	ErrInsufficientPermissions = errors.New("insufficient permissions")
	ErrEntityNotFound          = errors.New("entity not found or invalid entity")
	// ErrElevationRequired refuses an installation role that would reach an organization's data
	// without an active elevation.
	ErrElevationRequired = fmt.Errorf("%w: the system role reaches an organization only while elevated",
		ErrInsufficientPermissions)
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

// Check reports whether granted covers required, either directly, through the same scope on an
// organization or workspace that owns the entity, or through a system scope of the same level or
// system admin for any level. A system scope covers an organization, workspace or resource only
// while the request's principal is elevated; that reach is recorded through reqctx.ReachOrg and
// marks the request as using operator authority.
// It returns a [DeniedError] wrapping [ErrEntityNotFound] when the entity does not exist or
// [ErrInsufficientPermissions] when no granted scope covers it, and the wrapped database error
// when the owner lookup fails.
func (a *Authorizer) Check(ctx context.Context, granted []queries.EntityScope, required ...queries.EntityScope) error {
	parents := make(map[queries.Entity][]queries.EntityScope)
	for _, scope := range required {
		if _, err := a.checkOne(ctx, granted, scope, parents); err != nil {
			return err
		}
	}
	return nil
}

// SystemReach reports whether granted reaches required only through a system scope, recording the
// reach as Check does. A caller whose entity grants cover required gets false and records nothing,
// as does one neither covers. A system scope without an elevation gets ErrElevationRequired, unless
// the caller's entity grants cover part of required, which they then list alone.
func (a *Authorizer) SystemReach(
	ctx context.Context,
	granted []queries.EntityScope,
	required queries.EntityScope,
) (bool, error) {
	parents := make(map[queries.Entity][]queries.EntityScope)
	reached, err := a.checkOne(ctx, granted, required, parents)
	if !denied(err) {
		return reached, err
	}
	if !errors.Is(err, ErrElevationRequired) {
		return false, nil
	}
	within, withinErr := a.grantsWithin(ctx, granted, required, parents)
	if withinErr != nil || within {
		return false, withinErr
	}
	return false, err
}

// grantsWithin reports whether a workspace or resource grant in granted lies inside required's entity.
func (a *Authorizer) grantsWithin(
	ctx context.Context,
	granted []queries.EntityScope,
	required queries.EntityScope,
	parents map[queries.Entity][]queries.EntityScope,
) (bool, error) {
	target := queries.Entity{Type: required.EntityType, ID: required.EntityID}
	for _, grant := range granted {
		if grant.EntityType != queries.EntityTypeWorkspace && grant.EntityType != queries.EntityTypeResource {
			continue
		}
		owners, err := a.parents(ctx, grant, parents)
		if errors.Is(err, ErrEntityNotFound) {
			continue
		}
		if err != nil {
			return false, err
		}
		inside := func(owner queries.EntityScope) bool {
			return queries.Entity{Type: owner.EntityType, ID: owner.EntityID} == target
		}
		if slices.ContainsFunc(owners, inside) {
			return true, nil
		}
	}
	return false, nil
}

// checkOne is Check for one required scope. When a system scope reaches an organization, it
// records the reach and reports true; an entity grant or an installation entity reaches nothing.
func (a *Authorizer) checkOne(
	ctx context.Context,
	granted []queries.EntityScope,
	required queries.EntityScope,
	parents map[queries.Entity][]queries.EntityScope,
) (bool, error) {
	system := slices.ContainsFunc(granted, func(scope queries.EntityScope) bool {
		return scope.EntityType == queries.EntityTypeSystem && coversSystem(scope.Scope, required.Scope)
	})
	covered, owners, err := a.entityCovers(ctx, granted, required, parents)
	switch {
	case errors.Is(err, ErrEntityNotFound):
		return false, refusal(required, missingEntity(ctx, system))
	case err != nil:
		return false, err
	case covered:
		return false, nil
	case system && installationEntity(required):
		return false, nil
	case !system:
		return false, refusal(required, ErrInsufficientPermissions)
	case !reqctx.Elevated(ctx):
		return false, refusal(required, ErrElevationRequired)
	}
	reached := required.EntityID
	if required.EntityType != queries.EntityTypeOrganization {
		reached = owners[0].EntityID
	}
	reqctx.MarkOperatorAuthority(ctx)
	if err := reqctx.ReachOrg(ctx, reached); err != nil {
		return false, fmt.Errorf("record operator access to organization %s: %w", reached, err)
	}
	return true, nil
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
					err := a.contains(ctx, grant, candidate, parents)
					if denied(err) {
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

// contains reports whether grant covers required, as when bounding one grant by another. A system
// scope covers only the installation's own entities there: an organization's data needs an entity
// grant on both sides.
func (a *Authorizer) contains(
	ctx context.Context,
	grant queries.EntityScope,
	required queries.EntityScope,
	parents map[queries.Entity][]queries.EntityScope,
) error {
	if grant.EntityType == queries.EntityTypeSystem {
		if installationEntity(required) && coversSystem(grant.Scope, required.Scope) {
			return nil
		}
		return ErrInsufficientPermissions
	}
	covered, _, err := a.entityCovers(ctx, []queries.EntityScope{grant}, required, parents)
	if err != nil || covered {
		return err
	}
	return ErrInsufficientPermissions
}

// entityCovers reports whether the organization, workspace, resource and user scopes in granted
// cover required, directly or through the organization or workspace that owns its entity, and
// returns those owners.
func (a *Authorizer) entityCovers(
	ctx context.Context,
	granted []queries.EntityScope,
	required queries.EntityScope,
	parents map[queries.Entity][]queries.EntityScope,
) (bool, []queries.EntityScope, error) {
	direct := slices.ContainsFunc(granted, func(scope queries.EntityScope) bool {
		sameEntity := scope.EntityType == required.EntityType && scope.EntityID == required.EntityID
		return sameEntity && covers(scope.Scope, required.Scope)
	})
	if direct || installationEntity(required) {
		return direct, nil, nil
	}
	owners, err := a.parents(ctx, required, parents)
	if err != nil {
		return false, nil, err
	}
	for _, owner := range owners {
		owner.Scope = required.Scope
		if slices.Contains(granted, owner) {
			return true, owners, nil
		}
	}
	return false, owners, nil
}

// refusal is err as the denial of required, or nil when err is nil.
func refusal(required queries.EntityScope, err error) error {
	if err == nil {
		return nil
	}
	return &DeniedError{Required: required, err: err}
}

// missingEntity answers a check of an entity that does not exist. An elevated system role passes,
// so the handler answers for the missing entity as it does for any caller who may read it.
func missingEntity(ctx context.Context, system bool) error {
	if system && reqctx.Elevated(ctx) {
		return nil
	}
	return ErrEntityNotFound
}

// installationEntity reports whether required names the installation's own records rather than
// an organization's data.
func installationEntity(required queries.EntityScope) bool {
	return required.EntityType == queries.EntityTypeSystem || required.EntityType == queries.EntityTypeUser
}

// denied reports whether err refuses a check rather than failing it.
func denied(err error) bool {
	return errors.Is(err, ErrInsufficientPermissions) || errors.Is(err, ErrEntityNotFound)
}

// parents returns the organization, then the workspace, that own required's entity, from the
// cache when an earlier check looked them up.
func (a *Authorizer) parents(
	ctx context.Context,
	required queries.EntityScope,
	cache map[queries.Entity][]queries.EntityScope,
) ([]queries.EntityScope, error) {
	entity := queries.Entity{Type: required.EntityType, ID: required.EntityID}
	if implied, ok := cache[entity]; ok {
		return implied, nil
	}
	var implied []queries.EntityScope
	switch required.EntityType {
	case queries.EntityTypeOrganization:
		return nil, nil
	case queries.EntityTypeWorkspace:
		orgID, err := a.queries.GetOrganizationIDByWorkspaceID(ctx, required.EntityID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrEntityNotFound
		}
		if err != nil {
			return nil, fmt.Errorf("look up workspace owner: %w", err)
		}
		implied = []queries.EntityScope{
			{EntityType: queries.EntityTypeOrganization, EntityID: orgID},
		}
	case queries.EntityTypeResource:
		ids, err := a.queries.GetWorkspaceOrganizationIDByResourceID(ctx, required.EntityID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrEntityNotFound
		}
		if err != nil {
			return nil, fmt.Errorf("look up resource owner: %w", err)
		}
		implied = []queries.EntityScope{
			{EntityType: queries.EntityTypeOrganization, EntityID: ids.OrgID},
			{EntityType: queries.EntityTypeWorkspace, EntityID: ids.WorkspaceID},
		}
	default:
		return nil, ErrEntityNotFound
	}
	cache[entity] = implied
	return implied, nil
}

// ReadableEntities are the entities granted lets a caller read. System is installation read, which
// reads the installation's own records; reaching an organization's data with it needs SystemReach.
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

// ReadableWorkspaces reports whether granted reads every workspace of the organization, and if not,
// the workspaces it reads through their own grants.
func (a *Authorizer) ReadableWorkspaces(
	ctx context.Context,
	granted []queries.EntityScope,
	orgID uuid.UUID,
) (bool, []uuid.UUID, error) {
	orgRead := queries.EntityScope{
		EntityType: queries.EntityTypeOrganization,
		EntityID:   orgID,
		Scope:      queries.ScopeRead,
	}
	err := a.Check(ctx, granted, orgRead)
	if denied(err) {
		return false, a.ReadableEntities(granted).Workspaces, nil
	}
	return err == nil, nil, err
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

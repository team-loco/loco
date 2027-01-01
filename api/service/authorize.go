package service

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
)

// authorize checks that the caller holds action on the entity id. A caller without a principal
// gets Unauthenticated and one whose scopes do not cover the action gets PermissionDenied.
func authorize(ctx context.Context, authorizer *authz.Authorizer, action actions.Action, id uuid.UUID) error {
	p, err := principalFrom(ctx)
	if err != nil {
		return err
	}
	return check(ctx, authorizer, p, actions.New(action, id))
}

// authorizeSystem is authorize for an action on the installation rather than one entity.
func authorizeSystem(ctx context.Context, authorizer *authz.Authorizer, action actions.Action) error {
	p, err := principalFrom(ctx)
	if err != nil {
		return err
	}
	return check(ctx, authorizer, p, actions.NewSystem(action))
}

// authorizeEither passes a caller whom either check allows, and runs the second only when the first
// refuses. A caller both refuse gets the first refusal.
func authorizeEither(first, second func() error) error {
	refused := first()
	if !accessDenied(refused) {
		return refused
	}
	if err := second(); !accessDenied(err) {
		return err
	}
	return refused
}

// requireSession returns the caller when it signed in with a session, and PermissionDenied for
// an API token.
func requireSession(ctx context.Context) (reqctx.Principal, error) {
	p, err := principalFrom(ctx)
	if err != nil {
		return reqctx.Principal{}, err
	}
	if p.SessionID == uuid.Nil {
		return reqctx.Principal{}, connect.NewError(connect.CodePermissionDenied, publicSessionRequired)
	}
	return p, nil
}

// grantedResourceIDs returns the resources the scopes name directly, with any scope.
func grantedResourceIDs(scopes []genDb.EntityScope) []uuid.UUID {
	var ids []uuid.UUID
	for _, scope := range scopes {
		if scope.EntityType == genDb.EntityTypeResource {
			ids = append(ids, scope.EntityID)
		}
	}
	return ids
}

// principalFrom returns the caller the auth interceptor attached to ctx.
func principalFrom(ctx context.Context) (reqctx.Principal, error) {
	p, ok := reqctx.PrincipalFrom(ctx)
	if !ok {
		return reqctx.Principal{}, connect.NewError(connect.CodeUnauthenticated, publicUnauthorized)
	}
	return p, nil
}

// check is authorize for a handler that already holds the principal.
func check(ctx context.Context, authorizer *authz.Authorizer, p reqctx.Principal, required ...genDb.EntityScope) error {
	err := checkAuthority(ctx, authorizer, p.Scopes, required...)
	if err == nil {
		return nil
	}
	if accessDenied(err) {
		return permissionDenied(err)
	}
	return fmt.Errorf("check access: %w", err)
}

// parseIDs parses a repeated request field holding entity IDs; it returns nil for an empty field.
func parseIDs(field string, values []string) ([]uuid.UUID, error) {
	if len(values) == 0 {
		return nil, nil
	}
	ids := make([]uuid.UUID, 0, len(values))
	for _, value := range values {
		id, err := parseID(field, value)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// parseID parses a request field holding an entity ID.
func parseID(field, value string) (uuid.UUID, error) {
	id, err := uuid.Parse(value)
	if err != nil {
		return uuid.Nil, connect.NewError(connect.CodeInvalidArgument, "invalid "+field).WithCause(err)
	}
	return id, nil
}

// checkAuthority prefers entity grants when they suffice for the action.
func checkAuthority(
	ctx context.Context,
	authorizer *authz.Authorizer,
	granted []genDb.EntityScope,
	required ...genDb.EntityScope,
) error {
	entityGrants := slices.DeleteFunc(slices.Clone(granted), func(scope genDb.EntityScope) bool {
		return scope.EntityType == genDb.EntityTypeSystem
	})
	err := authorizer.Check(ctx, entityGrants, required...)
	if len(entityGrants) == len(granted) || !accessDenied(err) {
		return err
	}
	if err := authorizer.Check(ctx, granted, required...); err != nil {
		return err
	}
	reqctx.MarkOperatorAuthority(ctx)
	return nil
}

// systemReach is authz.SystemReach for a request: a system scope without an elevation gets the
// refusal that asks for one.
func systemReach(
	ctx context.Context,
	authorizer *authz.Authorizer,
	p reqctx.Principal,
	required genDb.EntityScope,
) (bool, error) {
	reached, err := authorizer.SystemReach(ctx, p.Scopes, required)
	if errors.Is(err, authz.ErrElevationRequired) {
		return false, permissionDenied(err)
	}
	if err != nil {
		return false, fmt.Errorf("check operator access: %w", err)
	}
	return reached, nil
}

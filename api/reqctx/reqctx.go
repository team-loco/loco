// Package reqctx carries the values the request interceptors attach to a context: the request
// ID and procedure, and the authenticated principal.
package reqctx

import (
	"context"
	"net/netip"
	"sync/atomic"

	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/internal/rpc"
)

type key int

const (
	requestKey key = iota
	principalKey
	authorityKey
)

// Request identifies one RPC call and where it came from.
type Request struct {
	ID        string
	Procedure string
	// ClientIP is ClientAddress's answer; invalid when unknown.
	ClientIP  netip.Addr
	UserAgent string
}

// Principal is the caller the auth interceptor authenticated.
type Principal struct {
	// Entity is the credential scope owner; API-token identity is ActorID.
	Entity    genDb.Entity
	Scopes    []genDb.EntityScope
	ActorType genDb.DeploymentActorType
	ActorID   uuid.UUID
	// UserID is the human principal for a session or personal token, and Nil for an owned token.
	UserID uuid.UUID
	// SessionID is set only for a Loco session.
	SessionID uuid.UUID
	// Method identifies dashboard, CLI, and API token callers.
	Method genDb.DeploymentMethod
	Token  string
}

// WithRequest keeps the ID in rpc's context value, so outgoing RPC clients forward it.
func WithRequest(ctx context.Context, r Request) context.Context {
	ctx = rpc.WithRequestID(ctx, r.ID)
	r.ID = ""
	return context.WithValue(ctx, requestKey, r)
}

func RequestFrom(ctx context.Context) (Request, bool) {
	r, ok := ctx.Value(requestKey).(Request)
	r.ID, _ = rpc.RequestIDFrom(ctx)
	return r, ok
}

func WithPrincipal(ctx context.Context, p Principal) context.Context {
	if ctx.Value(authorityKey) == nil {
		ctx = context.WithValue(ctx, authorityKey, new(atomic.Bool))
	}
	return context.WithValue(ctx, principalKey, p)
}

// PrincipalFrom reports false on public procedures and outside RPC handlers.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey).(Principal)
	return p, ok
}

// MarkOperatorAuthority preserves an installation requirement across the request's checks.
func MarkOperatorAuthority(ctx context.Context) {
	if authority, ok := ctx.Value(authorityKey).(*atomic.Bool); ok {
		authority.Store(true)
	}
}

// OperatorAuthority reports whether any check in the request needed installation authority.
func OperatorAuthority(ctx context.Context) bool {
	authority, ok := ctx.Value(authorityKey).(*atomic.Bool)
	return ok && authority.Load()
}

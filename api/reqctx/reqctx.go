// Package reqctx carries the values the request interceptors attach to a context: the request
// ID and procedure, and the authenticated principal.
package reqctx

import (
	"context"
	"errors"
	"net/netip"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/internal/rpc"
)

type key int

const (
	requestKey key = iota
	principalKey
	authorityKey
	reachKey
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
	// Elevation is the user's active break-glass elevation, nil when it has none. Only while it
	// lasts does an installation role reach organizations' data.
	Elevation *Elevation
}

// Elevation is a user's break-glass elevation of their installation role.
type Elevation struct {
	ID     uuid.UUID
	Reason string
	EndsAt time.Time
}

// Elevated reports whether the request's principal has an elevation that has not ended.
func Elevated(ctx context.Context) bool {
	p, ok := PrincipalFrom(ctx)
	if !ok || p.Elevation == nil {
		return false
	}
	return time.Now().Before(p.Elevation.EndsAt)
}

// ReachRecorder records that the request's elevated principal reached an organization's data.
type ReachRecorder func(ctx context.Context, orgID uuid.UUID) error

// WithReachRecorder makes ReachOrg call record.
func WithReachRecorder(ctx context.Context, record ReachRecorder) context.Context {
	return context.WithValue(ctx, reachKey, record)
}

var errNoReachRecorder = errors.New("an elevated request has no reach recorder")

// ReachOrg records that the request's elevated principal reached orgID's data. It fails when the
// request has no recorder, so an unrecorded reach is refused instead of passing unaudited.
func ReachOrg(ctx context.Context, orgID uuid.UUID) error {
	record, ok := ctx.Value(reachKey).(ReachRecorder)
	if !ok {
		return errNoReachRecorder
	}
	return record(ctx, orgID)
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

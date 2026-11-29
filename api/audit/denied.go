package audit

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"connectrpc.com/connect/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/reqctx"
)

// Denial holds the permission a request was refused, once an authorization check notes one.
type Denial struct {
	required atomic.Pointer[genDb.EntityScope]
}

type denialKey struct{}

// WithDenial returns a context whose authorization checks note a refusal in the returned Denial.
func WithDenial(ctx context.Context) (context.Context, *Denial) {
	d := &Denial{}
	return context.WithValue(ctx, denialKey{}, d), d
}

// Deny notes that the request was refused required; its denied record targets required's entity.
func Deny(ctx context.Context, required genDb.EntityScope) {
	if d, ok := ctx.Value(denialKey{}).(*Denial); ok {
		d.required.CompareAndSwap(nil, &required)
	}
}

// RecordDenied writes, in its own transaction, a denied record of the action a state-changing RPC
// failed with err would have recorded. It writes nothing for a read-only RPC, a request without a
// principal, or a failure no authorization check refused. A repeat of the principal's denied record
// of the same action and target from the last minute adds to its repeat count.
func RecordDenied(ctx context.Context, pool *pgxpool.Pool, d *Denial, err error) error {
	p, ok := reqctx.PrincipalFrom(ctx)
	if !ok {
		return nil
	}
	request, ok := reqctx.RequestFrom(ctx)
	if !ok || len(declared[request.Procedure]) == 0 {
		return nil
	}
	reason, denied := d.reason(err)
	if !denied {
		return nil
	}
	a := deniedAction(declared[request.Procedure][0], d.required.Load())
	who := requestPrincipal(p)
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		q := genDb.New(tx)
		folded, foldErr := q.FoldDeniedAuditRecord(ctx, genDb.FoldDeniedAuditRecordParams{
			PrincipalID: &who.id, Action: a.Name, TargetType: targetType(a.Target), TargetID: a.Target.ID,
		})
		if foldErr != nil {
			return fmt.Errorf("fold denied audit record %s: %w", a.Name, foldErr)
		}
		if folded > 0 {
			return nil
		}
		params, paramsErr := recordParams(ctx, q, who, a)
		if paramsErr != nil {
			return paramsErr
		}
		params.Outcome, params.OutcomeReason = genDb.AuditOutcomeDenied, &reason
		return insert(ctx, q, params)
	})
}

// reason is why the request was refused: the permission a check noted, or the message of a
// PermissionDenied error a handler returned without one.
func (d *Denial) reason(err error) (string, bool) {
	if required := d.required.Load(); required != nil {
		return fmt.Sprintf("requires %s:%s", required.EntityType, required.Scope), true
	}
	if connectErr, ok := errors.AsType[*connect.Error](err); ok && connectErr.Code() == connect.CodePermissionDenied {
		return connectErr.Message(), true
	}
	return "", false
}

// deniedAction is a record of name targeting the entity required is on. A system permission
// has no target and belongs to the installation audit.
func deniedAction(name string, required *genDb.EntityScope) Action {
	a := Action{Name: name}
	if required == nil || required.EntityType == genDb.EntityTypeSystem {
		return a
	}
	id := required.EntityID
	a.Target = Target{Type: string(required.EntityType), ID: &id}
	switch required.EntityType {
	case genDb.EntityTypeOrganization:
		a.OrgID = &id
	case genDb.EntityTypeWorkspace:
		a.WorkspaceID = &id
	}
	return a
}

func targetType(t Target) *string {
	if t.Type == "" {
		return nil
	}
	return &t.Type
}

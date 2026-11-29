package audit

import (
	"context"
	"errors"
	"fmt"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/authz"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/advisorylock"
	"github.com/team-loco/loco/api/reqctx"
)

// deniedWriteTimeout bounds writing a denied record once the request that was refused has ended.
const deniedWriteTimeout = 5 * time.Second

// RecordDenied writes, in its own transaction, a denied record of a state-changing RPC that failed
// with err. It writes nothing for a read-only RPC, a request without a principal, or a failure that
// is neither a refused authorization check nor PermissionDenied. A repeat of the principal's
// denied record of the same action and target from the last minute adds to its repeat count.
func RecordDenied(ctx context.Context, pool *pgxpool.Pool, err error) error {
	p, ok := reqctx.PrincipalFrom(ctx)
	if !ok {
		return nil
	}
	request, ok := reqctx.RequestFrom(ctx)
	if !ok {
		return nil
	}
	name, audited := deniedActionName(request.Procedure)
	if !audited {
		return nil
	}
	refused, _ := errors.AsType[*authz.DeniedError](err)
	reason, denied := deniedReason(refused, err)
	if !denied {
		return nil
	}
	a := deniedAction(name, refused)
	who := requestPrincipal(p)
	// A refused action used no authority, so the record never marks an installation operator.
	who.userID = uuid.Nil
	// The record outlives the request: a client that disconnects after its refusal is still recorded.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deniedWriteTimeout)
	defer cancel()
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		q := genDb.New(tx)
		if lockErr := q.LockDeniedAuditKey(ctx, genDb.LockDeniedAuditKeyParams{
			Class: advisorylock.DeniedAudit, Key: deniedKey(who.id, a),
		}); lockErr != nil {
			return fmt.Errorf("lock denied audit record %s: %w", a.Name, lockErr)
		}
		folded, foldErr := q.FoldDeniedAuditRecord(ctx, genDb.FoldDeniedAuditRecordParams{
			PrincipalID: &who.id, Action: a.Name, TargetType: targetType(a.Target), TargetID: a.Target.ID,
		})
		if foldErr != nil {
			return fmt.Errorf("fold denied audit record %s: %w", a.Name, foldErr)
		}
		if folded > 0 {
			return nil
		}
		if a.Target.ID != nil {
			targetName, nameErr := q.GetDeniedTargetName(ctx, genDb.GetDeniedTargetNameParams{
				TargetType: a.Target.Type, TargetID: *a.Target.ID,
			})
			if nameErr != nil {
				return fmt.Errorf("read denied audit target name: %w", nameErr)
			}
			a.Target.Name = targetName
		}
		params, paramsErr := recordParams(ctx, q, who, a)
		if paramsErr != nil {
			return paramsErr
		}
		params.Outcome, params.OutcomeReason = genDb.AuditOutcomeDenied, &reason
		return insert(ctx, q, params)
	})
}

// deniedReason is why the request was refused: the scope a check refused, or the message of a
// PermissionDenied error a handler returned without a check.
func deniedReason(refused *authz.DeniedError, err error) (string, bool) {
	if refused != nil {
		return fmt.Sprintf("requires %s:%s", refused.Required.EntityType, refused.Required.Scope), true
	}
	if connectErr, ok := errors.AsType[*connect.Error](err); ok && connectErr.Code() == connect.CodePermissionDenied {
		return connectErr.Message(), true
	}
	return "", false
}

// deniedAction is a record of name targeting the entity the refused scope is on. A system scope
// has no target and belongs to the installation audit.
func deniedAction(name string, refused *authz.DeniedError) Action {
	a := Action{Name: name}
	if refused == nil || refused.Required.EntityType == genDb.EntityTypeSystem {
		return a
	}
	id := refused.Required.EntityID
	a.Target = Target{Type: string(refused.Required.EntityType), ID: &id}
	switch refused.Required.EntityType {
	case genDb.EntityTypeOrganization:
		a.OrgID = &id
	case genDb.EntityTypeWorkspace:
		a.WorkspaceID = &id
	}
	return a
}

// deniedKey names the records one fold may count into: one principal, action and target.
func deniedKey(principalID uuid.UUID, a Action) string {
	target := ""
	if a.Target.ID != nil {
		target = a.Target.ID.String()
	}
	return principalID.String() + "/" + a.Name + "/" + a.Target.Type + "/" + target
}

func targetType(t Target) *string {
	if t.Type == "" {
		return nil
	}
	return &t.Type
}

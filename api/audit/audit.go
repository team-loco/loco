// Package audit records who did what: the audit trail of actions principals take, apart from the
// operational events components observe.
package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/tracing"
	"github.com/team-loco/loco/api/reqctx"
)

// targetResource and targetUser are events.SubjectResource and events.SubjectUser; an action on a
// resource is scoped to it.
const (
	targetResource = "resource"
	targetUser     = "user"
)

// Masked replaces a secret field's value in Changes.
const Masked = "[masked]"

// Target is what an action changed or tried to change, with its name when the action happened.
type Target struct {
	Type string
	ID   *uuid.UUID
	Name string
}

// Change is one field's value before and after an update.
type Change struct {
	Before any `json:"before"`
	After  any `json:"after"`
}

// Action is one audited action. Its organization is derived from its workspace, and its workspace
// from its resource, when left unset.
type Action struct {
	// ID, when set, is the record's ID; a caller that keeps a reference to the record chooses it.
	ID            uuid.UUID
	Name          string
	OrgID         *uuid.UUID
	WorkspaceID   *uuid.UUID
	ResourceID    *uuid.UUID
	EnvironmentID *uuid.UUID
	Target        Target
	Changes       map[string]Change
	Data          map[string]any
}

var errNoPrincipal = errors.New("an audit record needs the request's principal")

// Record writes a succeeded action by the request's principal, in the caller's transaction.
func Record(ctx context.Context, q genDb.Querier, a Action) error {
	p, ok := reqctx.PrincipalFrom(ctx)
	if !ok {
		return errNoPrincipal
	}
	if request, ok := reqctx.RequestFrom(ctx); ok && !Declares(request.Procedure, a.Name) {
		// The record is still written: a missing declaration is a code defect, not the caller's error.
		slog.ErrorContext(ctx, "procedure records an audit action it does not declare",
			"procedure", request.Procedure, "action", a.Name)
	}
	return write(ctx, q, requestPrincipal(p), a)
}

// requestPrincipal is who a request's principal is in an audit record.
func requestPrincipal(p reqctx.Principal) principal {
	who := principal{userID: p.UserID}
	switch p.ActorType {
	case genDb.DeploymentActorTypeApiToken:
		who.kind, who.id, who.credential = genDb.PrincipalTypeApiToken, p.ActorID, genDb.CredentialTypeApiToken
		who.credentialID, who.tokenOwner = &p.ActorID, p.Entity
	default:
		who.kind, who.id, who.credential = genDb.PrincipalTypeUser, p.ActorID, genDb.CredentialTypeSession
		if p.Method == genDb.DeploymentMethodCli {
			who.credential = genDb.CredentialTypeCliSession
		}
		if p.SessionID != uuid.Nil {
			who.credentialID = &p.SessionID
		}
	}
	return who
}

// RecordUser writes a succeeded action by a user who signs in with credential, before the request
// carries a principal.
func RecordUser(
	ctx context.Context, q genDb.Querier, userID uuid.UUID, credential genDb.CredentialType, a Action,
) error {
	return write(ctx, q, principal{
		kind: genDb.PrincipalTypeUser, id: userID, userID: userID, credential: credential,
	}, a)
}

// RecordSystem writes a succeeded action Loco took by itself.
func RecordSystem(ctx context.Context, q genDb.Querier, a Action) error {
	return write(ctx, q, principal{kind: genDb.PrincipalTypeSystem, credential: genDb.CredentialTypeNone}, a)
}

type principal struct {
	kind         genDb.PrincipalType
	id           uuid.UUID
	userID       uuid.UUID
	credential   genDb.CredentialType
	credentialID *uuid.UUID
	// tokenOwner is the entity that owns an API token principal.
	tokenOwner genDb.Entity
}

func write(ctx context.Context, q genDb.Querier, who principal, a Action) error {
	params, err := recordParams(ctx, q, who, a)
	if err != nil {
		return err
	}
	return insert(ctx, q, params)
}

func insert(ctx context.Context, q genDb.Querier, params genDb.InsertAuditRecordParams) error {
	if !recordable(params) {
		return fmt.Errorf("audit action %q is not in audit.Actions", params.Action)
	}
	if _, err := q.InsertAuditRecord(ctx, params); err != nil {
		return fmt.Errorf("insert audit record %s: %w", params.Action, err)
	}
	return nil
}

// recordable reports whether the record's action is a listed one, or the name of a procedure that
// declares several actions, which a denied record of that procedure carries.
func recordable(params genDb.InsertAuditRecordParams) bool {
	return slices.Contains(Actions, params.Action) ||
		(params.Outcome == genDb.AuditOutcomeDenied && declared["/"+params.Action] != nil)
}

// recordParams is a succeeded record of a by who.
func recordParams(
	ctx context.Context, q genDb.Querier, who principal, a Action,
) (genDb.InsertAuditRecordParams, error) {
	if err := scope(ctx, q, &a); err != nil {
		return genDb.InsertAuditRecordParams{}, err
	}
	params := genDb.InsertAuditRecordParams{
		Action:         a.Name,
		Outcome:        genDb.AuditOutcomeSucceeded,
		OrgID:          a.OrgID,
		WorkspaceID:    a.WorkspaceID,
		ResourceID:     a.ResourceID,
		EnvironmentID:  a.EnvironmentID,
		TargetID:       a.Target.ID,
		TargetName:     a.Target.Name,
		PrincipalType:  who.kind,
		CredentialType: who.credential,
		CredentialID:   who.credentialID,
		Traceparent:    tracing.Origin(ctx),
	}
	if a.Target.Type != "" {
		params.TargetType = &a.Target.Type
	}
	if err := nameTarget(ctx, q, &params); err != nil {
		return genDb.InsertAuditRecordParams{}, err
	}
	if err := snapshot(ctx, q, who, &params); err != nil {
		return genDb.InsertAuditRecordParams{}, err
	}
	operator, err := actedAsOperator(ctx, q, a.OrgID, who.userID)
	if err != nil {
		return genDb.InsertAuditRecordParams{}, err
	}
	params.ActedAsOperator = operator
	if request, ok := reqctx.RequestFrom(ctx); ok {
		if request.ID != "" {
			params.RequestID = &request.ID
		}
		if who.kind != genDb.PrincipalTypeSystem {
			if request.ClientIP.IsValid() {
				params.ClientIp = &request.ClientIP
			}
			params.UserAgent = request.UserAgent
		}
	}
	if params.Changes, err = encode(a.Changes); err != nil {
		return genDb.InsertAuditRecordParams{}, fmt.Errorf("encode audit changes: %w", err)
	}
	if params.Data, err = encode(a.Data); err != nil {
		return genDb.InsertAuditRecordParams{}, fmt.Errorf("encode audit data: %w", err)
	}
	if a.ID != uuid.Nil {
		params.ID = &a.ID
	}
	return params, nil
}

// snapshot copies the principal's name and email, or the token's name, into params. A principal
// whose row the request itself removed, such as a user deleting their account, keeps its ID only.
func snapshot(ctx context.Context, q genDb.Querier, who principal, params *genDb.InsertAuditRecordParams) error {
	switch who.kind {
	case genDb.PrincipalTypeUser:
		params.PrincipalID = &who.id
		user, err := q.GetAuditUser(ctx, who.id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read audit principal user %s: %w", who.id, err)
		}
		params.PrincipalEmail = user.Email
		if user.Name != nil {
			params.PrincipalName = *user.Name
		}
	case genDb.PrincipalTypeApiToken:
		params.PrincipalID = &who.id
		params.TokenOwnerType, params.TokenOwnerID = &who.tokenOwner.Type, &who.tokenOwner.ID
		name, err := q.GetAuditTokenName(ctx, who.id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read audit principal token %s: %w", who.id, err)
		}
		params.PrincipalName, params.CredentialName = name, name
	}
	return nil
}

func scope(ctx context.Context, q genDb.Querier, a *Action) error {
	if a.ResourceID == nil && a.Target.Type == targetResource {
		a.ResourceID = a.Target.ID
	}
	if a.WorkspaceID == nil && a.ResourceID != nil {
		res, err := q.GetResourceByID(ctx, *a.ResourceID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("look up audit resource: %w", err)
		}
		if err == nil {
			a.WorkspaceID = &res.WorkspaceID
		}
	}
	if a.OrgID == nil && a.WorkspaceID != nil {
		orgID, err := q.GetOrganizationIDByWorkspaceID(ctx, *a.WorkspaceID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("look up audit workspace: %w", err)
		}
		if err == nil {
			a.OrgID = &orgID
		}
	}
	return nil
}

// actedAsOperator reports whether the acting user holds no role in the organization, an
// organization, workspace or resource scope in it. The lookup locks the roles it finds, so a
// removal racing the insert waits and the record sees the role the user had.
func actedAsOperator(ctx context.Context, q genDb.Querier, orgID *uuid.UUID, userID uuid.UUID) (bool, error) {
	if orgID == nil || userID == uuid.Nil {
		return false, nil
	}
	roles, err := q.LockUserRolesInOrganization(ctx, genDb.LockUserRolesInOrganizationParams{
		OrgID: orgID, UserID: userID,
	})
	if err != nil {
		return false, fmt.Errorf("look up the principal's roles in the audit organization: %w", err)
	}
	return len(roles) == 0, nil
}

func encode[T any](value map[string]T) ([]byte, error) {
	if value == nil {
		return []byte("{}"), nil
	}
	return json.Marshal(value)
}

// Diff pairs each field in after with its value in before.
func Diff[T any](before, after map[string]T) map[string]Change {
	changes := make(map[string]Change, len(after))
	for field, value := range after {
		changes[field] = Change{Before: before[field], After: value}
	}
	return changes
}

// nameTarget fills an unnamed target's name from the row it names, as the transaction sees it.
func nameTarget(ctx context.Context, q genDb.Querier, params *genDb.InsertAuditRecordParams) error {
	if params.TargetName != "" {
		return nil
	}
	if params.TargetType == nil || params.TargetID == nil {
		return nil
	}
	name, err := q.GetAuditTargetName(ctx, genDb.GetAuditTargetNameParams{
		TargetType: *params.TargetType, TargetID: *params.TargetID,
	})
	if err != nil {
		return fmt.Errorf("read audit target name: %w", err)
	}
	params.TargetName = name
	return nil
}

// UserTarget is the user as an action's target, named by the email they have now.
func UserTarget(ctx context.Context, q genDb.Querier, userID uuid.UUID) (Target, error) {
	target := Target{Type: targetUser, ID: &userID}
	user, err := q.GetAuditUser(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return target, nil
	}
	if err != nil {
		return Target{}, fmt.Errorf("read audit target user %s: %w", userID, err)
	}
	target.Name = user.Email
	return target, nil
}

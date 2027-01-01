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

// targetResource, targetUser and targetOrganization are events.SubjectResource, events.SubjectUser
// and events.SubjectOrg; an action on a resource is scoped to it.
const (
	targetResource     = "resource"
	targetUser         = "user"
	targetOrganization = "organization"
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

// Push is a push to GitHub the system acts on: the pusher's GitHub login and the pushed commit.
type Push struct {
	Login  string
	Commit string
}

type pushKey struct{}

// WithPush makes Record write the actions under ctx as the system's, acting on push.
func WithPush(ctx context.Context, push Push) context.Context {
	return context.WithValue(ctx, pushKey{}, push)
}

// PushFrom returns the push WithPush set on ctx.
func PushFrom(ctx context.Context) (Push, bool) {
	push, ok := ctx.Value(pushKey{}).(Push)
	return push, ok
}

type systemKey struct{}

// WithSystem makes Record write the actions under ctx as ones Loco took by itself.
func WithSystem(ctx context.Context) context.Context {
	return context.WithValue(ctx, systemKey{}, true)
}

// Record writes a succeeded action by the request's principal, or by the system under WithSystem or for a
// push WithPush set, in the caller's transaction.
func Record(ctx context.Context, q genDb.Querier, a Action) error {
	if ctx.Value(systemKey{}) != nil {
		return RecordSystem(ctx, q, a)
	}
	if push, ok := PushFrom(ctx); ok {
		return write(ctx, q, principal{
			kind: genDb.PrincipalTypeSystem, credential: genDb.CredentialTypeNone, name: push.Login,
		}, a)
	}
	p, ok := reqctx.PrincipalFrom(ctx)
	if !ok {
		return errNoPrincipal
	}
	if request, ok := reqctx.RequestFrom(ctx); ok && !Declares(request.Procedure, a.Name) {
		// The record is still written: a missing declaration is a code defect, not the caller's error.
		slog.ErrorContext(ctx, "procedure records an audit action it does not declare",
			"procedure", request.Procedure, "action", a.Name)
	}
	who := requestPrincipal(p)
	who.operator = reqctx.OperatorAuthority(ctx)
	return write(ctx, q, who, a)
}

// RecordOperatorAccess writes the request principal's first reach into orgID's data through an
// elevation, as an OrgOperatorAccessed record in that organization's log. Any procedure, a read
// included, may record it, so no procedure declares it.
func RecordOperatorAccess(ctx context.Context, q genDb.Querier, orgID uuid.UUID, data map[string]any) error {
	p, ok := reqctx.PrincipalFrom(ctx)
	if !ok {
		return errNoPrincipal
	}
	who := requestPrincipal(p)
	who.operator = true
	return write(ctx, q, who, Action{
		Name:   OrgOperatorAccessed,
		OrgID:  &orgID,
		Target: Target{Type: targetOrganization, ID: &orgID},
		Data:   data,
	})
}

// requestPrincipal is who a request's principal is in an audit record.
func requestPrincipal(p reqctx.Principal) principal {
	who := principal{}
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
		kind: genDb.PrincipalTypeUser, id: userID, credential: credential,
	}, a)
}

// RecordSystem writes a succeeded action Loco took by itself.
func RecordSystem(ctx context.Context, q genDb.Querier, a Action) error {
	return write(ctx, q, principal{kind: genDb.PrincipalTypeSystem, credential: genDb.CredentialTypeNone}, a)
}

type principal struct {
	kind         genDb.PrincipalType
	id           uuid.UUID
	operator     bool
	credential   genDb.CredentialType
	credentialID *uuid.UUID
	// tokenOwner is the entity that owns an API token principal.
	tokenOwner genDb.Entity
	// name is the GitHub login of the pusher the system acts for.
	name string
}

func write(ctx context.Context, q genDb.Querier, who principal, a Action) error {
	if !recordable(a.Name, false) {
		return unlistedAction(a.Name)
	}
	params, err := recordParams(ctx, q, who, a)
	if err != nil {
		return err
	}
	return insert(ctx, q, params)
}

func insert(ctx context.Context, q genDb.Querier, params genDb.InsertAuditRecordParams) error {
	if _, err := q.InsertAuditRecord(ctx, params); err != nil {
		return fmt.Errorf("insert audit record %s: %w", params.Action, err)
	}
	return nil
}

func unlistedAction(name string) error {
	return fmt.Errorf("audit action %q is not in audit.Actions", name)
}

// recordable reports whether name is a listed action, or, for a denied record, the name of a
// procedure that declares several actions.
func recordable(name string, denied bool) bool {
	return slices.Contains(Actions, name) || (denied && declared["/"+name] != nil)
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
	params.ActedAsOperator = a.OrgID != nil && who.operator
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
	var err error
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
	params.PrincipalName = who.name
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

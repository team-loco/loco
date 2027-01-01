package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/purge"
	"github.com/team-loco/loco/api/reqctx"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

var (
	ErrOrgNotFound                   = rpcerr.NewCoded(connect.CodeNotFound, "organization not found")
	ErrOrgHasWorkspacesWithResources = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"organization has workspaces with resources",
	)
	ErrNotOrgMember = rpcerr.NewCoded(connect.CodeFailedPrecondition,
		"user is not a member of the workspace's organization; add them to the organization first",
	)
	ErrRemoveSelfFromOrg = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"you cannot remove yourself from the organization",
	)
	errOrgMemberNotFound = rpcerr.NewCoded(connect.CodeNotFound, "organization member not found")
	errLastOrgAdmin      = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"organization must keep at least one active admin",
	)
	errInvalidOrgRole              = rpcerr.NewCoded(connect.CodeInvalidArgument, "role must be Admin or Member")
	errCreateIfMissingForOtherUser = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"create_if_missing requires user_id to be the caller",
	)
)

const firstWorkspaceName = "default"

// OrgServer implements the OrgService gRPC server
type OrgServer struct {
	db          *pgxpool.Pool
	queries     genDb.Querier
	authz       *authz.Authorizer
	invitations InvitationConfig
	counts      *configv1.CountLimits
	purges      *purge.Queue
}

// NewOrgServer creates a new OrgServer instance
func NewOrgServer(
	db *pgxpool.Pool,
	queries genDb.Querier,
	invitations InvitationConfig,
	counts *configv1.CountLimits,
	purges *purge.Queue,
) *OrgServer {
	return &OrgServer{
		db:          db,
		purges:      purges,
		queries:     queries,
		invitations: invitations,
		authz:       authz.New(queries),
		counts:      counts,
	}
}

// CreateOrg creates a new organization
func (s *OrgServer) CreateOrg(
	ctx context.Context,
	req *orgv1.CreateOrgRequest,
) (*orgv1.CreateOrgResponse, error) {
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	if p.UserID == uuid.Nil {
		return nil, connect.NewError(connect.CodePermissionDenied, publicPermissionDenied)
	}
	if err = check(ctx, s.authz, p, actions.New(actions.CreateOrg, p.UserID)); err != nil {
		return nil, err
	}
	user, err := s.queries.GetUserByID(ctx, p.UserID)
	if err != nil {
		return nil, fmt.Errorf("get user: %w", err)
	}

	orgName := req.GetName()
	if orgName == "" {
		orgName = defaultOrgName(user)
	}

	var org genDb.Organization
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		lockedCtx, lockErr := lockUserMutation(ctx, qtx, p.UserID)
		if lockErr != nil {
			return lockErr
		}
		if accessErr := authorize(lockedCtx, authz.New(qtx), actions.CreateOrg, p.UserID); accessErr != nil {
			return accessErr
		}
		var createErr error
		org, createErr = createOrgInTx(lockedCtx, qtx, s.counts, p.UserID, orgName)
		return createErr
	})
	if err != nil {
		return nil, err
	}

	return &orgv1.CreateOrgResponse{
		OrgId: org.ID.String(),
		Name:  org.Name,
	}, nil
}

func createOrgInTx(
	ctx context.Context,
	qtx *genDb.Queries,
	counts *configv1.CountLimits,
	userID uuid.UUID,
	name string,
) (genDb.Organization, error) {
	if _, err := qtx.LockUserForMembership(ctx, userID); err != nil {
		return genDb.Organization{}, fmt.Errorf("lock user: %w", err)
	}
	created, err := qtx.CountOrgsCreatedBy(ctx, new(userID))
	if err != nil {
		return genDb.Organization{}, fmt.Errorf("count organizations: %w", err)
	}
	if err = limits.OrgsPerUser.Check(limits.Install(counts), created, 1); err != nil {
		return genDb.Organization{}, err
	}
	org, err := qtx.CreateOrg(ctx, genDb.CreateOrgParams{
		Name:      name,
		CreatedBy: new(userID),
	})
	if err != nil {
		return genDb.Organization{}, fmt.Errorf("create organization: %w", err)
	}

	err = authz.ApplyRoles(ctx, qtx, userID, []genDb.EntityScope{
		{EntityType: genDb.EntityTypeOrganization, EntityID: org.ID, Scope: genDb.ScopeRead},
		{EntityType: genDb.EntityTypeOrganization, EntityID: org.ID, Scope: genDb.ScopeWrite},
		{EntityType: genDb.EntityTypeOrganization, EntityID: org.ID, Scope: genDb.ScopeAdmin},
	}, []genDb.EntityScope{})
	if err != nil {
		return genDb.Organization{}, fmt.Errorf("grant roles on organization %s: %w", org.ID, err)
	}

	if err := audit.Record(ctx, qtx, audit.Action{
		Name:   audit.OrgCreated,
		OrgID:  new(org.ID),
		Target: audit.Target{Type: events.SubjectOrg, ID: new(org.ID)},
		Data:   map[string]any{events.FieldName: org.Name},
	}); err != nil {
		return genDb.Organization{}, err
	}
	return org, nil
}

// GetOrg retrieves an organization by ID
func (s *OrgServer) GetOrg(
	ctx context.Context,
	req *orgv1.GetOrgRequest,
) (*orgv1.GetOrgResponse, error) {
	orgID, err := parseID("org_id", req.GetOrgId())
	if err != nil {
		return nil, err
	}
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	org, err := s.queries.GetOrgByID(ctx, orgID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrOrgNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get organization: %w", err)
	}

	// Return NotFound (not PermissionDenied) to prevent org-existence probing. An operator who
	// must elevate first already sees every organization, so their refusal says to elevate.
	err = s.authz.Check(ctx, p.Scopes, actions.New(actions.GetOrg, org.ID))
	if errors.Is(err, authz.ErrElevationRequired) {
		return nil, permissionDenied(err)
	}
	if accessDenied(err) {
		return nil, ErrOrgNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("check access: %w", err)
	}

	return &orgv1.GetOrgResponse{Organization: orgToProto(org)}, nil
}

// ListUserOrgs lists organizations for a user
func (s *OrgServer) ListUserOrgs(
	ctx context.Context,
	req *orgv1.ListUserOrgsRequest,
) (*orgv1.ListUserOrgsResponse, error) {
	userID, err := parseID("user_id", req.GetUserId())
	if err != nil {
		return nil, err
	}
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	if err = check(ctx, s.authz, p, actions.New(actions.ListUserOrgs, userID)); err != nil {
		return nil, err
	}

	pageSize := normalizePageSize(req.GetPageSize())

	cursor, cursorErr := decodePositionCursor(req.GetPageToken())
	if cursorErr != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidPageToken).WithCause(cursorErr)
	}

	if req.GetCreateIfMissing() {
		if err = s.createFirstOrg(ctx, p, userID); err != nil {
			return nil, err
		}
	}

	orgs, err := s.queries.ListOrgsForUser(ctx, genDb.ListOrgsForUserParams{
		UserID:        userID,
		Name:          req.GetName(),
		Limit:         pageSize + 1,
		PageToken:     cursor.ID,
		PageCreatedAt: cursor.CreatedAt,
	})
	if err != nil {
		return nil, fmt.Errorf("list organizations: %w", err)
	}
	orgs, token := trimPage(orgs, pageSize, func(row genDb.ListOrgsForUserRow) (uuid.UUID, time.Time) {
		return row.Organization.ID, row.Organization.CreatedAt
	})

	var orgResponses []*orgv1.Organization
	for _, org := range orgs {
		response := orgToProto(org.Organization)
		response.WorkspaceCount = new(org.WorkspaceCount)
		response.MemberCount = new(org.MemberCount)
		response.Scopes = org.Scopes
		orgResponses = append(orgResponses, response)
	}

	total, err := totalCount(ctx, req.GetIncludeTotalCount(), func(ctx context.Context, limit int32) (int64, error) {
		return s.queries.CountOrgsForUser(
			ctx,
			genDb.CountOrgsForUserParams{UserID: userID, Name: req.GetName(), Limit: limit},
		)
	})
	if err != nil {
		return nil, fmt.Errorf("count organizations: %w", err)
	}
	created, err := s.queries.CountOrgsCreatedBy(ctx, new(userID))
	if err != nil {
		return nil, fmt.Errorf("count organizations created: %w", err)
	}

	return &orgv1.ListUserOrgsResponse{
		Orgs:          orgResponses,
		NextPageToken: token,
		TotalCount:    total,
		CreatedCount:  int32(min(created, math.MaxInt32)),
	}, nil
}

func (s *OrgServer) createFirstOrg(ctx context.Context, p reqctx.Principal, userID uuid.UUID) error {
	if p.UserID != userID {
		return errCreateIfMissingForOtherUser
	}
	return withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		lockedCtx, lockErr := lockUserMutation(ctx, qtx, userID)
		if lockErr != nil {
			return lockErr
		}
		fresh, principalErr := principalFrom(lockedCtx)
		if principalErr != nil {
			return principalErr
		}
		existing, err := qtx.ListOrgsForUser(lockedCtx, genDb.ListOrgsForUserParams{UserID: userID, Limit: 1})
		if err != nil {
			return fmt.Errorf("list organizations: %w", err)
		}
		if len(existing) > 0 {
			return nil
		}
		if authzErr := check(
			lockedCtx,
			authz.New(qtx),
			fresh,
			actions.New(actions.CreateOrg, userID),
		); authzErr != nil {
			return authzErr
		}
		user, err := qtx.GetUserByID(lockedCtx, userID)
		if err != nil {
			return fmt.Errorf("get user: %w", err)
		}
		org, err := createOrgInTx(lockedCtx, qtx, s.counts, userID, defaultOrgName(user))
		if err != nil {
			return err
		}
		_, err = createWorkspaceInTx(lockedCtx, qtx, s.counts, genDb.CreateWorkspaceParams{
			OrgID:     org.ID,
			Name:      firstWorkspaceName,
			CreatedBy: userID,
		})
		return err
	})
}

func defaultOrgName(user genDb.User) string {
	name := derefString(user.Name)
	if name == "" {
		name = user.Email
	}
	return name + "'s Org"
}

// UpdateOrg renames an organization. It succeeds without an audit record when the name stays the same.
func (s *OrgServer) UpdateOrg(
	ctx context.Context,
	req *orgv1.UpdateOrgRequest,
) (*orgv1.UpdateOrgResponse, error) {
	orgID, err := parseID("org_id", req.GetOrgId())
	if err != nil {
		return nil, err
	}
	if err = authorize(ctx, s.authz, actions.UpdateOrg, orgID); err != nil {
		return nil, err
	}

	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		org, loadErr := qtx.LockOrgForUpdate(ctx, orgID)
		if errors.Is(loadErr, pgx.ErrNoRows) {
			return ErrOrgNotFound
		}
		if loadErr != nil {
			return fmt.Errorf("get organization: %w", loadErr)
		}
		if req.Name == nil || req.GetName() == org.Name {
			return nil
		}
		_, updateErr := qtx.UpdateOrgName(ctx, genDb.UpdateOrgNameParams{ID: orgID, Name: req.GetName()})
		if updateErr != nil {
			return fmt.Errorf("rename organization: %w", updateErr)
		}
		return audit.Record(ctx, qtx, audit.Action{
			Name:    audit.OrgUpdated,
			OrgID:   new(orgID),
			Target:  audit.Target{Type: events.SubjectOrg, ID: new(orgID), Name: org.Name},
			Changes: map[string]audit.Change{events.FieldName: {Before: org.Name, After: req.GetName()}},
		})
	})
	if err != nil {
		return nil, err
	}

	return &orgv1.UpdateOrgResponse{
		OrgId: req.GetOrgId(),
	}, nil
}

// DeleteOrg deletes an organization
func (s *OrgServer) DeleteOrg(
	ctx context.Context,
	req *orgv1.DeleteOrgRequest,
) (*orgv1.DeleteOrgResponse, error) {
	orgID, err := parseID("org_id", req.GetOrgId())
	if err != nil {
		return nil, err
	}
	if err = authorize(ctx, s.authz, actions.DeleteOrg, orgID); err != nil {
		return nil, err
	}

	err = inTx(ctx, s.db, func(tx pgx.Tx) error {
		qtx := genDb.New(tx)
		if lockErr := qtx.LockOrgForDeletion(ctx, orgID); lockErr != nil {
			return fmt.Errorf("lock organization: %w", lockErr)
		}
		if lockErr := qtx.LockOrgWorkspacesForDeletion(ctx, orgID); lockErr != nil {
			return fmt.Errorf("lock organization workspaces: %w", lockErr)
		}
		if volumeErr := checkNoVolumes(ctx, qtx, genDb.ListHeldVolumesParams{OrgID: &orgID}); volumeErr != nil {
			return volumeErr
		}
		hasResources, queryErr := qtx.OrgHasWorkspacesWithResources(ctx, orgID)
		if queryErr != nil {
			return fmt.Errorf("check organization resources: %w", queryErr)
		}
		if hasResources {
			return ErrOrgHasWorkspacesWithResources
		}
		// Recorded first: deleting the organization removes the actor's roles in it.
		if recordErr := audit.Record(ctx, qtx, audit.Action{
			Name:   audit.OrgDeleted,
			OrgID:  new(orgID),
			Target: audit.Target{Type: events.SubjectOrg, ID: new(orgID)},
		}); recordErr != nil {
			return recordErr
		}
		if deleteErr := qtx.DeleteOrg(ctx, orgID); deleteErr != nil {
			return fmt.Errorf("delete organization: %w", deleteErr)
		}
		return s.purges.Enqueue(ctx, tx, purge.Org(orgID))
	})
	if err != nil {
		return nil, err
	}

	return &orgv1.DeleteOrgResponse{}, nil
}

func (s *OrgServer) ListOrgMembers(
	ctx context.Context,
	req *orgv1.ListOrgMembersRequest,
) (*orgv1.ListOrgMembersResponse, error) {
	orgID, err := parseID("org_id", req.GetOrgId())
	if err != nil {
		return nil, err
	}
	if err = authorize(ctx, s.authz, actions.ListOrgMembers, orgID); err != nil {
		return nil, err
	}

	pageSize := normalizePageSize(req.GetPageSize())

	cursor, cursorErr := decodePositionCursor(req.GetPageToken())
	if cursorErr != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidPageToken).WithCause(cursorErr)
	}

	rows, err := s.queries.ListOrgMembersWithDetails(ctx, genDb.ListOrgMembersWithDetailsParams{
		EntityID:      orgID,
		Limit:         pageSize + 1,
		PageToken:     cursor.ID,
		PageCreatedAt: cursor.CreatedAt,
	})
	if err != nil {
		return nil, fmt.Errorf("list organization members: %w", err)
	}
	rows, token := trimPage(rows, pageSize, func(m genDb.ListOrgMembersWithDetailsRow) (uuid.UUID, time.Time) {
		return m.ID, m.JoinedAt
	})

	members := make([]*orgv1.OrgMember, len(rows))
	for i, row := range rows {
		user := &orgv1.User{
			Id:        row.ID.String(),
			Email:     row.Email,
			Name:      derefString(row.Name),
			AvatarUrl: derefString(row.AvatarUrl),
		}
		members[i] = &orgv1.OrgMember{
			User: user, Scopes: row.Scopes,
			JoinedAt:    timestamppb.New(row.JoinedAt),
			LastLoginAt: optionalTimestamp(row.LastLoginAt),
		}
	}

	return &orgv1.ListOrgMembersResponse{
		Members:       members,
		NextPageToken: token,
	}, nil
}

func (s *OrgServer) SetOrgMemberRole(
	ctx context.Context,
	req *orgv1.SetOrgMemberRoleRequest,
) (*orgv1.SetOrgMemberRoleResponse, error) {
	orgID, err := parseID("org_id", req.GetOrgId())
	if err != nil {
		return nil, err
	}
	userID, err := parseID("user_id", req.GetUserId())
	if err != nil {
		return nil, err
	}
	var scopes []genDb.Scope
	switch req.GetRole() {
	case orgv1.OrgRole_ORG_ROLE_ADMIN:
		scopes = []genDb.Scope{genDb.ScopeRead, genDb.ScopeWrite, genDb.ScopeAdmin}
	case orgv1.OrgRole_ORG_ROLE_MEMBER:
		scopes = []genDb.Scope{genDb.ScopeMember}
	default:
		return nil, errInvalidOrgRole
	}
	if err = authorize(ctx, s.authz, actions.SetOrgMemberRole, orgID); err != nil {
		return nil, err
	}
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		lockedCtx, lockErr := lockUserMutation(ctx, qtx, userID)
		if lockErr != nil {
			return lockErr
		}
		if err = lockOrgMembership(lockedCtx, qtx, orgID, actions.SetOrgMemberRole); err != nil {
			return err
		}
		member, memberErr := qtx.IsOrgMember(lockedCtx, genDb.IsOrgMemberParams{UserID: userID, OrgID: orgID})
		if memberErr != nil {
			return fmt.Errorf("check organization membership: %w", memberErr)
		}
		if !member {
			return errOrgMemberNotFound
		}
		if req.GetRole() == orgv1.OrgRole_ORG_ROLE_MEMBER {
			if err = keepOrgAdmin(lockedCtx, qtx, orgID, userID); err != nil {
				return err
			}
		}
		held, heldErr := qtx.GetUserScopesOnEntity(lockedCtx, genDb.GetUserScopesOnEntityParams{
			UserID: userID, EntityType: genDb.EntityTypeOrganization, EntityID: orgID,
		})
		if heldErr != nil {
			return fmt.Errorf("get organization member scopes: %w", heldErr)
		}
		previous := make([]genDb.Scope, len(held))
		for i, grant := range held {
			previous[i] = grant.Scope
		}
		var add, remove []genDb.EntityScope
		for _, scope := range []genDb.Scope{genDb.ScopeMember, genDb.ScopeRead, genDb.ScopeWrite, genDb.ScopeAdmin} {
			grant := genDb.EntityScope{EntityType: genDb.EntityTypeOrganization, EntityID: orgID, Scope: scope}
			if slices.Contains(scopes, scope) {
				add = append(add, grant)
			} else {
				remove = append(remove, grant)
			}
		}
		if err = authz.ApplyRoles(lockedCtx, qtx, userID, add, remove); err != nil {
			return err
		}
		target, targetErr := audit.UserTarget(lockedCtx, qtx, userID)
		if targetErr != nil {
			return targetErr
		}
		return audit.Record(lockedCtx, qtx, audit.Action{
			Name:    audit.OrgMemberRoleChanged,
			OrgID:   new(orgID),
			Target:  target,
			Changes: map[string]audit.Change{events.FieldScopes: {Before: previous, After: scopes}},
			Data:    map[string]any{events.FieldScopes: scopes},
		})
	})
	if err != nil {
		return nil, err
	}
	return &orgv1.SetOrgMemberRoleResponse{}, nil
}

func lockOrgMembership(
	ctx context.Context,
	qtx *genDb.Queries,
	orgID uuid.UUID,
	action actions.Action,
) error {
	// Serialize removals and demotions before counting admins or trusting the caller's scopes.
	if _, err := qtx.LockOrgForMembership(ctx, orgID); errors.Is(err, pgx.ErrNoRows) {
		return ErrOrgNotFound
	} else if err != nil {
		return fmt.Errorf("lock organization: %w", err)
	}
	p, err := principalFrom(ctx)
	if err != nil {
		return err
	}
	return check(ctx, authz.New(qtx), p, actions.New(action, orgID))
}

func keepOrgAdmin(ctx context.Context, qtx *genDb.Queries, orgID, userID uuid.UUID) error {
	needsSuccessor, err := qtx.OrgAdminHasNoActiveSuccessor(ctx, genDb.OrgAdminHasNoActiveSuccessorParams{
		OrgID: orgID, UserID: userID,
	})
	if err != nil {
		return fmt.Errorf("check active organization admins: %w", err)
	}
	if needsSuccessor {
		return errLastOrgAdmin
	}
	return nil
}

func (s *OrgServer) RemoveOrgMember(
	ctx context.Context,
	req *orgv1.RemoveOrgMemberRequest,
) (*orgv1.RemoveOrgMemberResponse, error) {
	orgID, err := parseID("org_id", req.GetOrgId())
	if err != nil {
		return nil, err
	}
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	if err = check(ctx, s.authz, p, actions.New(actions.RemoveOrgMember, orgID)); err != nil {
		return nil, err
	}

	userID := uuid.MustParse(req.GetUserId())
	if userID == p.UserID {
		return nil, ErrRemoveSelfFromOrg
	}

	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		lockedCtx, lockErr := lockUserMutation(ctx, qtx, userID)
		if lockErr != nil {
			return lockErr
		}
		if err = lockOrgMembership(lockedCtx, qtx, orgID, actions.RemoveOrgMember); err != nil {
			return err
		}
		if err = keepOrgAdmin(lockedCtx, qtx, orgID, userID); err != nil {
			return err
		}
		target, targetErr := audit.UserTarget(lockedCtx, qtx, userID)
		if targetErr != nil {
			return targetErr
		}
		// Recorded first, so the record sees the roles the principal held when it acted.
		if recordErr := audit.Record(lockedCtx, qtx, audit.Action{
			Name:   audit.OrgMemberRemoved,
			OrgID:  new(orgID),
			Target: target,
		}); recordErr != nil {
			return recordErr
		}
		removed, removeErr := qtx.RemoveOrgMember(lockedCtx, genDb.RemoveOrgMemberParams{
			UserID: userID,
			OrgID:  orgID,
		})
		if removeErr != nil {
			return fmt.Errorf("remove organization member: %w", removeErr)
		}
		if removed == 0 {
			return errNothingRemoved
		}
		return nil
	})
	if errors.Is(err, errNothingRemoved) {
		return &orgv1.RemoveOrgMemberResponse{}, nil
	}
	if err != nil {
		return nil, err
	}

	return &orgv1.RemoveOrgMemberResponse{}, nil
}

func orgToProto(org genDb.Organization) *orgv1.Organization {
	return &orgv1.Organization{
		Id:               org.ID.String(),
		Name:             org.Name,
		CreatedBy:        uuidString(org.CreatedBy),
		CreatedAt:        timestamppb.New(org.CreatedAt),
		UpdatedAt:        timestamppb.New(org.UpdatedAt),
		SuspendedAt:      optionalTimestamp(org.SuspendedAt),
		SuspensionReason: derefString(org.SuspensionReason),
	}
}

// derefString safely dereferences a string pointer, returning an empty string if nil.
func derefString(s *string) string {
	if s != nil {
		return *s
	}
	return ""
}

package service

import (
	"context"
	"errors"
	"fmt"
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
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
	"github.com/team-loco/loco/internal/rpcerr"
)

var (
	ErrWorkspaceNotFound     = rpcerr.NewCoded(connect.CodeNotFound, "workspace not found")
	ErrWorkspaceHasResources = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"workspace has resources, delete them first",
	)
	errWorkspaceMemberNotFound = rpcerr.NewCoded(connect.CodeNotFound, "workspace member not found")
)

// WorkspaceServer implements the WorkspaceService gRPC server
type WorkspaceServer struct {
	db      *pgxpool.Pool
	queries genDb.Querier
	authz   *authz.Authorizer
	counts  *configv1.CountLimits
	purges  *purge.Queue
}

// NewWorkspaceServer creates a new WorkspaceServer instance
func NewWorkspaceServer(
	db *pgxpool.Pool,
	queries genDb.Querier,
	counts *configv1.CountLimits,
	purges *purge.Queue,
) *WorkspaceServer {
	return &WorkspaceServer{db: db, queries: queries, authz: authz.New(queries), counts: counts, purges: purges}
}

// CreateWorkspace creates a new workspace
func (s *WorkspaceServer) CreateWorkspace(
	ctx context.Context,
	req *workspacev1.CreateWorkspaceRequest,
) (*workspacev1.CreateWorkspaceResponse, error) {
	orgID, err := parseID("org_id", req.GetOrgId())
	if err != nil {
		return nil, err
	}
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	if err = check(ctx, s.authz, p, actions.New(actions.CreateWorkspace, orgID)); err != nil {
		return nil, err
	}
	var wsID uuid.UUID
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		lockedCtx, lockErr := lockUserMutation(ctx, qtx)
		if lockErr != nil {
			return lockErr
		}
		if accessErr := authorize(lockedCtx, authz.New(qtx), actions.CreateWorkspace, orgID); accessErr != nil {
			return accessErr
		}
		var createErr error
		wsID, createErr = createWorkspaceInTx(lockedCtx, qtx, s.counts, genDb.CreateWorkspaceParams{
			OrgID:       orgID,
			Name:        req.GetName(),
			Description: req.Description,
			CreatedBy:   p.ActorID,
		})
		return createErr
	})
	if err != nil {
		return nil, err
	}

	return &workspacev1.CreateWorkspaceResponse{
		WorkspaceId: wsID.String(),
	}, nil
}

func createWorkspaceInTx(
	ctx context.Context,
	qtx *genDb.Queries,
	counts *configv1.CountLimits,
	params genDb.CreateWorkspaceParams,
) (uuid.UUID, error) {
	if _, err := qtx.LockOrgForCreate(ctx, params.OrgID); errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrOrgNotFound
	} else if err != nil {
		return uuid.Nil, fmt.Errorf("lock organization: %w", err)
	}
	existing, err := qtx.CountOrgWorkspaces(ctx, params.OrgID)
	if err != nil {
		return uuid.Nil, fmt.Errorf("count workspaces: %w", err)
	}
	if err = checkOrgLimit(ctx, qtx, counts, limits.WorkspacesPerOrg, params.OrgID, existing, 1); err != nil {
		return uuid.Nil, err
	}
	wsID, err := qtx.CreateWorkspace(ctx, params)
	if err != nil {
		return uuid.Nil, fmt.Errorf("insert workspace: %w", err)
	}

	p, err := principalFrom(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	if p.UserID != uuid.Nil {
		err = authz.ApplyRoles(ctx, qtx, p.UserID, []genDb.EntityScope{
			{EntityType: genDb.EntityTypeWorkspace, EntityID: wsID, Scope: genDb.ScopeRead},
			{EntityType: genDb.EntityTypeWorkspace, EntityID: wsID, Scope: genDb.ScopeWrite},
			{EntityType: genDb.EntityTypeWorkspace, EntityID: wsID, Scope: genDb.ScopeAdmin},
		}, []genDb.EntityScope{})
		if err != nil {
			return uuid.Nil, fmt.Errorf("grant roles on workspace %s: %w", wsID, err)
		}
	}

	if _, err := qtx.CreateEnvironment(ctx, genDb.CreateEnvironmentParams{
		ID:          uuid.Must(uuid.NewV7()),
		WorkspaceID: wsID,
		Slug:        defaultEnvironmentName,
		Name:        defaultEnvironmentName,
		CreatedBy:   params.CreatedBy,
	}); err != nil {
		return uuid.Nil, fmt.Errorf("create production environment of workspace %s: %w", wsID, err)
	}

	if err := audit.Record(ctx, qtx, audit.Action{
		Name:        audit.WorkspaceCreated,
		OrgID:       new(params.OrgID),
		WorkspaceID: new(wsID),
		Target:      audit.Target{Type: events.SubjectWorkspace, ID: new(wsID)},
		Data:        map[string]any{events.FieldName: params.Name},
	}); err != nil {
		return uuid.Nil, err
	}
	return wsID, nil
}

// GetWorkspace retrieves a workspace by ID
func (s *WorkspaceServer) GetWorkspace(
	ctx context.Context,
	req *workspacev1.GetWorkspaceRequest,
) (*workspacev1.GetWorkspaceResponse, error) {
	workspaceID, err := parseID("workspace_id", req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	if err = authorize(ctx, s.authz, actions.GetWorkspace, workspaceID); err != nil {
		return nil, err
	}
	ws, err := s.queries.GetWorkspaceByIDQuery(ctx, workspaceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrWorkspaceNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get workspace: %w", err)
	}
	orgs := orgLimits{queries: s.queries, defaults: s.counts}
	workspace, err := workspaceToProto(ctx, &orgs, ws)
	if err != nil {
		return nil, err
	}
	contents, err := s.queries.CountWorkspaceContents(ctx, []uuid.UUID{workspaceID})
	if err != nil {
		return nil, fmt.Errorf("count workspace contents: %w", err)
	}
	for _, c := range contents {
		workspace.ResourceCount = new(c.ResourceCount)
		workspace.MemberCount = new(c.MemberCount)
		workspace.EnvironmentCount = new(c.EnvironmentCount)
		workspace.WebhookCount = new(c.WebhookCount)
	}
	return &workspacev1.GetWorkspaceResponse{Workspace: workspace}, nil
}

// ListUserWorkspaces retrieves all workspaces for a user
func (s *WorkspaceServer) ListUserWorkspaces(
	ctx context.Context,
	req *workspacev1.ListUserWorkspacesRequest,
) (*workspacev1.ListUserWorkspacesResponse, error) {
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	if p.Entity.Type != genDb.EntityTypeUser {
		return nil, rpcerr.New(connect.CodeUnauthenticated, ErrImproperUsage)
	}
	if err = check(ctx, s.authz, p, actions.New(actions.GetCurrentUserWorkspaces, p.Entity.ID)); err != nil {
		return nil, err
	}

	pageSize := normalizePageSize(req.GetPageSize())

	cursor, cursorErr := decodePositionCursor(req.GetPageToken())
	if cursorErr != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidPageToken).WithCause(cursorErr)
	}

	workspaceList, err := s.queries.ListWorkspacesForUser(ctx, genDb.ListWorkspacesForUserParams{
		UserID:        p.Entity.ID,
		Limit:         pageSize + 1,
		PageToken:     cursor.ID,
		PageCreatedAt: cursor.CreatedAt,
	})
	if err != nil {
		return nil, fmt.Errorf("list user workspaces: %w", err)
	}
	workspaceList, token := trimPage(
		workspaceList,
		pageSize,
		func(row genDb.ListWorkspacesForUserRow) (uuid.UUID, time.Time) { return row.ID, row.CreatedAt },
	)

	orgs := orgLimits{queries: s.queries, defaults: s.counts}
	var workspaces []*workspacev1.Workspace
	for _, ws := range workspaceList {
		workspace, convertErr := workspaceToProto(ctx, &orgs, genDb.GetWorkspaceByIDQueryRow(ws))
		if convertErr != nil {
			return nil, convertErr
		}
		workspaces = append(workspaces, workspace)
	}

	total, err := totalCount(ctx, req.GetIncludeTotalCount(), func(ctx context.Context, limit int32) (int64, error) {
		return s.queries.CountWorkspacesForUser(
			ctx,
			genDb.CountWorkspacesForUserParams{UserID: p.Entity.ID, Limit: limit},
		)
	})
	if err != nil {
		return nil, fmt.Errorf("count user workspaces: %w", err)
	}

	return &workspacev1.ListUserWorkspacesResponse{
		Workspaces:    workspaces,
		NextPageToken: token,
		TotalCount:    total,
	}, nil
}

// ListOrgWorkspaces lists all workspaces in an organization
func (s *WorkspaceServer) ListOrgWorkspaces(
	ctx context.Context,
	req *workspacev1.ListOrgWorkspacesRequest,
) (*workspacev1.ListOrgWorkspacesResponse, error) {
	orgID, err := parseID("org_id", req.GetOrgId())
	if err != nil {
		return nil, err
	}
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	if err = check(ctx, s.authz, p, actions.New(actions.ListWorkspaces, orgID)); err != nil {
		return nil, err
	}

	pageSize := normalizePageSize(req.GetPageSize())

	cursor, cursorErr := decodePositionCursor(req.GetPageToken())
	if cursorErr != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidPageToken).WithCause(cursorErr)
	}
	ids, err := parseIDs("workspace_ids", req.GetWorkspaceIds())
	if err != nil {
		return nil, err
	}

	allWorkspaces, workspaceIDs, err := s.authz.ReadableWorkspaces(ctx, p.Scopes, orgID)
	if err != nil {
		return nil, err
	}
	resourceIDs := grantedResourceIDs(p.Scopes)
	query := likePattern(req.GetQuery())
	workspaceList, err := s.queries.ListWorkspacesInOrg(ctx, genDb.ListWorkspacesInOrgParams{
		OrgID:         orgID,
		AllWorkspaces: allWorkspaces,
		WorkspaceIds:  workspaceIDs,
		ResourceIds:   resourceIDs,
		Query:         query,
		HasResources:  req.GetHasResources(),
		Ids:           ids,
		Limit:         pageSize + 1,
		PageToken:     cursor.ID,
		PageCreatedAt: cursor.CreatedAt,
	})
	if err != nil {
		return nil, fmt.Errorf("list organization workspaces: %w", err)
	}
	workspaceList, token := trimPage(
		workspaceList,
		pageSize,
		func(row genDb.ListWorkspacesInOrgRow) (uuid.UUID, time.Time) { return row.ID, row.CreatedAt },
	)

	canRead := func(id uuid.UUID) bool { return allWorkspaces || slices.Contains(workspaceIDs, id) }
	var readable []uuid.UUID
	for _, ws := range workspaceList {
		if canRead(ws.ID) {
			readable = append(readable, ws.ID)
		}
	}
	contents, err := s.queries.CountWorkspaceContents(ctx, readable)
	if err != nil {
		return nil, fmt.Errorf("count workspace contents: %w", err)
	}
	counts := make(map[uuid.UUID]genDb.CountWorkspaceContentsRow, len(contents))
	for _, c := range contents {
		counts[c.ID] = c
	}

	orgs := orgLimits{queries: s.queries, defaults: s.counts}
	var workspaces []*workspacev1.Workspace
	for _, ws := range workspaceList {
		workspace, convertErr := workspaceToProto(ctx, &orgs, genDb.GetWorkspaceByIDQueryRow(ws))
		if convertErr != nil {
			return nil, convertErr
		}
		if canRead(ws.ID) {
			workspace.ResourceCount = new(counts[ws.ID].ResourceCount)
			workspace.MemberCount = new(counts[ws.ID].MemberCount)
			workspace.EnvironmentCount = new(counts[ws.ID].EnvironmentCount)
			workspace.WebhookCount = new(counts[ws.ID].WebhookCount)
			workspaces = append(workspaces, workspace)
			continue
		}
		// Resource readers need identity and effective retention to query their telemetry.
		workspaces = append(workspaces, &workspacev1.Workspace{
			Id:                 workspace.GetId(),
			OrgId:              workspace.GetOrgId(),
			OrgName:            workspace.GetOrgName(),
			Name:               workspace.GetName(),
			EffectiveRetention: workspace.GetEffectiveRetention(),
		})
	}

	total, err := totalCount(ctx, req.GetIncludeTotalCount(), func(ctx context.Context, limit int32) (int64, error) {
		return s.queries.CountWorkspacesInOrg(ctx, genDb.CountWorkspacesInOrgParams{
			OrgID:         orgID,
			AllWorkspaces: allWorkspaces,
			WorkspaceIds:  workspaceIDs,
			ResourceIds:   resourceIDs,
			Query:         query,
			HasResources:  req.GetHasResources(),
			Ids:           ids,
			Limit:         limit,
		})
	})
	if err != nil {
		return nil, fmt.Errorf("count organization workspaces: %w", err)
	}

	return &workspacev1.ListOrgWorkspacesResponse{
		Workspaces:    workspaces,
		NextPageToken: token,
		TotalCount:    total,
	}, nil
}

// UpdateWorkspace updates a workspace
func (s *WorkspaceServer) UpdateWorkspace(
	ctx context.Context,
	req *workspacev1.UpdateWorkspaceRequest,
) (*workspacev1.UpdateWorkspaceResponse, error) {
	wsID, err := parseID("workspace_id", req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	if err = authorize(ctx, s.authz, actions.UpdateWorkspace, wsID); err != nil {
		return nil, err
	}

	params := genDb.UpdateWorkspaceParams{ID: wsID, Name: req.Name, Description: req.Description}

	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		row, lockErr := qtx.LockWorkspace(ctx, wsID)
		if errors.Is(lockErr, pgx.ErrNoRows) {
			return ErrWorkspaceNotFound
		}
		if lockErr != nil {
			return fmt.Errorf("lock workspace: %w", lockErr)
		}
		action := audit.Action{
			Name:        audit.WorkspaceUpdated,
			WorkspaceID: new(wsID),
			Target:      audit.Target{Type: events.SubjectWorkspace, ID: new(wsID), Name: row.Name},
			Data:        map[string]any{events.FieldName: row.Name},
		}
		// old and new hold only the fields the request sets.
		previous, changed := map[string]any{}, map[string]any{}
		if params.Name != nil {
			action.Data[events.FieldName] = req.GetName()
			previous[events.FieldName], changed[events.FieldName] = row.Name, req.GetName()
		}
		if params.Description != nil {
			previous[events.FieldDescription], changed[events.FieldDescription] = row.Description, req.GetDescription()
		}
		before := ownRetention(row.LogRetentionDays, row.TraceRetentionDays, row.MetricRetentionDays)
		after := before
		if requestsRetention(req) {
			counts, limitsErr := limits.ForOrg(ctx, qtx, s.counts, row.OrgID)
			if limitsErr != nil {
				return limitsErr
			}
			if after, limitsErr = updateRetention(req, counts, before); limitsErr != nil {
				return limitsErr
			}
			addRetentionData(previous, before)
			addRetentionData(changed, after)
		}
		action.Changes = audit.Diff(previous, changed)
		params.LogRetentionDays = after.LogDays
		params.TraceRetentionDays = after.TraceDays
		params.MetricRetentionDays = after.MetricDays
		if updateErr := qtx.UpdateWorkspace(ctx, params); updateErr != nil {
			return fmt.Errorf("update workspace: %w", updateErr)
		}
		return audit.Record(ctx, qtx, action)
	})
	if err != nil {
		return nil, err
	}

	return &workspacev1.UpdateWorkspaceResponse{
		WorkspaceId: req.GetWorkspaceId(),
	}, nil
}

// DeleteWorkspace deletes a workspace
func (s *WorkspaceServer) DeleteWorkspace(
	ctx context.Context,
	req *workspacev1.DeleteWorkspaceRequest,
) (*workspacev1.DeleteWorkspaceResponse, error) {
	wsID, err := parseID("workspace_id", req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	if err = authorize(ctx, s.authz, actions.DeleteWorkspace, wsID); err != nil {
		return nil, err
	}

	err = inTx(ctx, s.db, func(tx pgx.Tx) error {
		qtx := genDb.New(tx)
		deleted, orgErr := qtx.LockWorkspaceForDeletion(ctx, wsID)
		deletedOrgID := deleted.OrgID
		if errors.Is(orgErr, pgx.ErrNoRows) {
			return ErrWorkspaceNotFound
		}
		if orgErr != nil {
			return fmt.Errorf("lock workspace: %w", orgErr)
		}
		resources, listErr := qtx.LockWorkspaceResources(ctx, wsID)
		if listErr != nil {
			return fmt.Errorf("list workspace resources: %w", listErr)
		}
		if volumeErr := checkNoVolumes(ctx, qtx, genDb.ListHeldVolumesParams{WorkspaceID: &wsID}); volumeErr != nil {
			return volumeErr
		}
		if len(resources) > 0 && !req.GetConfirmDeleteApps() {
			return ErrWorkspaceHasResources
		}
		resourceIDs := make([]uuid.UUID, len(resources))
		for i, resource := range resources {
			resourceIDs[i] = resource.ID
		}
		if purgeErr := purgeBuckets(ctx, tx, qtx, s.purges, resourceIDs); purgeErr != nil {
			return purgeErr
		}
		for _, resource := range resources {
			if removeErr := removeResourcePlacements(ctx, qtx, resource.ID); removeErr != nil {
				return removeErr
			}
			if deleteErr := qtx.DeleteResource(ctx, resource.ID); deleteErr != nil {
				return fmt.Errorf("delete workspace resource: %w", deleteErr)
			}
			if eventErr := recordResourceDeleted(ctx, qtx, audit.Action{
				OrgID:       new(deletedOrgID),
				WorkspaceID: new(wsID),
				Target:      audit.Target{Type: events.SubjectResource, ID: new(resource.ID), Name: resource.Name},
				Data:        map[string]any{events.FieldName: resource.Name},
			}); eventErr != nil {
				return eventErr
			}
		}
		if removeErr := qtx.RemoveWorkspace(ctx, wsID); removeErr != nil {
			return fmt.Errorf("delete workspace: %w", removeErr)
		}
		if recordErr := audit.Record(ctx, qtx, audit.Action{
			Name:        audit.WorkspaceDeleted,
			OrgID:       new(deletedOrgID),
			WorkspaceID: new(wsID),
			Target:      audit.Target{Type: events.SubjectWorkspace, ID: new(wsID), Name: deleted.Name},
			Data:        map[string]any{events.FieldName: deleted.Name},
		}); recordErr != nil {
			return recordErr
		}
		return s.purges.Enqueue(ctx, tx, purge.Workspace(wsID))
	})
	if err != nil {
		return nil, err
	}

	return &workspacev1.DeleteWorkspaceResponse{}, nil
}

// CreateMember adds a member to a workspace with the given scopes
func (s *WorkspaceServer) CreateMember(
	ctx context.Context,
	req *workspacev1.CreateMemberRequest,
) (*workspacev1.CreateMemberResponse, error) {
	wsID, err := parseID("workspace_id", req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	validScopes := []genDb.Scope{genDb.ScopeRead, genDb.ScopeWrite, genDb.ScopeAdmin}
	var addScopes []genDb.EntityScope
	for _, sc := range req.GetScopes() {
		if !slices.Contains(validScopes, sc) {
			return nil, connect.Errorf(connect.CodeInvalidArgument, "invalid scope: %s", sc)
		}
		addScopes = append(addScopes, genDb.EntityScope{
			EntityType: genDb.EntityTypeWorkspace,
			EntityID:   wsID,
			Scope:      sc,
		})
	}
	required := append([]genDb.EntityScope{actions.New(actions.AddWorkspaceMember, wsID)}, addScopes...)
	if err = check(ctx, s.authz, p, required...); err != nil {
		return nil, err
	}

	userID, err := uuid.Parse(req.GetUserId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidUserID).WithCause(err)
	}
	grantedScopes := make([]string, len(addScopes))
	for i, sc := range addScopes {
		grantedScopes[i] = sc.Scope
	}
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		lockedCtx, lockErr := lockUserMutation(ctx, qtx, userID)
		if lockErr != nil {
			return lockErr
		}
		orgID, orgErr := qtx.GetOrganizationIDByWorkspaceID(lockedCtx, wsID)
		if errors.Is(orgErr, pgx.ErrNoRows) {
			return ErrWorkspaceNotFound
		}
		if orgErr != nil {
			return fmt.Errorf("get workspace organization: %w", orgErr)
		}
		fresh, principalErr := principalFrom(lockedCtx)
		if principalErr != nil {
			return principalErr
		}
		if accessErr := check(lockedCtx, authz.New(qtx), fresh, required...); accessErr != nil {
			return accessErr
		}
		isMember, memberErr := qtx.IsOrgMember(lockedCtx, genDb.IsOrgMemberParams{UserID: userID, OrgID: orgID})
		if memberErr != nil {
			return fmt.Errorf("check organization membership: %w", memberErr)
		}
		if !isMember {
			return ErrNotOrgMember
		}
		applyErr := authz.ApplyRoles(lockedCtx, qtx, userID, addScopes, nil)
		if pgForeignKeyConstraint(applyErr) == pgWorkspaceScopeReference {
			return ErrWorkspaceNotFound
		}
		if applyErr != nil {
			return applyErr
		}
		target, targetErr := audit.UserTarget(lockedCtx, qtx, userID)
		if targetErr != nil {
			return targetErr
		}
		return audit.Record(lockedCtx, qtx, audit.Action{
			Name:        audit.MemberAdded,
			WorkspaceID: new(wsID),
			Target:      target,
			Data:        map[string]any{events.FieldScopes: grantedScopes},
		})
	})
	if err != nil {
		return nil, err
	}

	return &workspacev1.CreateMemberResponse{
		WorkspaceId: req.GetWorkspaceId(),
		UserId:      req.GetUserId(),
	}, nil
}

// SetMemberScopes sets the scopes a workspace member holds on the workspace itself.
func (s *WorkspaceServer) SetMemberScopes(
	ctx context.Context,
	req *workspacev1.SetMemberScopesRequest,
) (*workspacev1.SetMemberScopesResponse, error) {
	wsID, err := parseID("workspace_id", req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	userID, err := parseID("user_id", req.GetUserId())
	if err != nil {
		return nil, err
	}
	if err = authorize(ctx, s.authz, actions.AddWorkspaceMember, wsID); err != nil {
		return nil, err
	}
	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		lockedCtx, lockErr := lockUserMutation(ctx, qtx, userID)
		if lockErr != nil {
			return lockErr
		}
		return setMemberScopes(lockedCtx, qtx, wsID, userID, req.GetScopes())
	})
	if err != nil {
		return nil, err
	}
	return &workspacev1.SetMemberScopesResponse{}, nil
}

// setMemberScopes runs under the member's user lock, which every change to their scopes takes.
func setMemberScopes(ctx context.Context, qtx *genDb.Queries, wsID, userID uuid.UUID, scopes []genDb.Scope) error {
	p, err := principalFrom(ctx)
	if err != nil {
		return err
	}
	held, err := qtx.GetUserScopesOnEntity(ctx, genDb.GetUserScopesOnEntityParams{
		UserID: userID, EntityType: genDb.EntityTypeWorkspace, EntityID: wsID,
	})
	if err != nil {
		return fmt.Errorf("get workspace member scopes: %w", err)
	}
	var before, after []genDb.Scope
	var add, remove []genDb.EntityScope
	for _, scope := range []genDb.Scope{genDb.ScopeRead, genDb.ScopeWrite, genDb.ScopeAdmin} {
		grant := genDb.EntityScope{EntityType: genDb.EntityTypeWorkspace, EntityID: wsID, Scope: scope}
		holds, wants := slices.Contains(held, genDb.GetUserScopesOnEntityRow(grant)), slices.Contains(scopes, scope)
		if holds {
			before = append(before, scope)
		}
		if wants {
			after = append(after, scope)
		}
		if wants && !holds {
			add = append(add, grant)
		}
		if holds && !wants {
			remove = append(remove, grant)
		}
	}
	required := append([]genDb.EntityScope{actions.New(actions.AddWorkspaceMember, wsID)}, add...)
	if len(remove) > 0 {
		required = append(required, actions.New(actions.RemoveWorkspaceMember, wsID))
	}
	if err = check(ctx, authz.New(qtx), p, required...); err != nil {
		return err
	}
	if len(held) == 0 {
		return errWorkspaceMemberNotFound
	}
	if len(add) == 0 && len(remove) == 0 {
		return nil
	}
	target, err := audit.UserTarget(ctx, qtx, userID)
	if err != nil {
		return err
	}
	// Recorded first, so a member lowering itself is marked by the roles it held when it acted.
	if err = audit.Record(ctx, qtx, audit.Action{
		Name:        audit.MemberAccessChanged,
		WorkspaceID: new(wsID),
		Target:      target,
		Changes:     map[string]audit.Change{events.FieldScopes: {Before: before, After: after}},
		Data:        map[string]any{events.FieldScopes: after},
	}); err != nil {
		return err
	}
	return authz.ApplyRoles(ctx, qtx, userID, add, remove)
}

// DeleteMember removes a member from a workspace by revoking all their workspace scopes
func (s *WorkspaceServer) DeleteMember(
	ctx context.Context,
	req *workspacev1.DeleteMemberRequest,
) (*workspacev1.DeleteMemberResponse, error) {
	wsID, err := parseID("workspace_id", req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	if err = authorize(ctx, s.authz, actions.RemoveWorkspaceMember, wsID); err != nil {
		return nil, err
	}

	userID, err := uuid.Parse(req.GetUserId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidUserID).WithCause(err)
	}

	err = withTx(ctx, s.db, func(qtx *genDb.Queries) error {
		lockedCtx, lockErr := lockUserMutation(ctx, qtx, userID)
		if lockErr != nil {
			return lockErr
		}
		if accessErr := authorize(lockedCtx, authz.New(qtx), actions.RemoveWorkspaceMember, wsID); accessErr != nil {
			return accessErr
		}
		target, targetErr := audit.UserTarget(lockedCtx, qtx, userID)
		if targetErr != nil {
			return targetErr
		}
		// Recorded first, so a member removing itself is marked by the roles it held when it acted.
		if recordErr := audit.Record(lockedCtx, qtx, audit.Action{
			Name:        audit.MemberRemoved,
			WorkspaceID: new(wsID),
			Target:      target,
		}); recordErr != nil {
			return recordErr
		}
		removed, removeErr := qtx.RemoveAllScopesForUserOnEntity(lockedCtx, genDb.RemoveAllScopesForUserOnEntityParams{
			UserID:     userID,
			EntityType: genDb.EntityTypeWorkspace,
			EntityID:   wsID,
		})
		if removeErr != nil {
			return fmt.Errorf("remove workspace scopes: %w", removeErr)
		}
		resourceScopes := genDb.RemoveResourceScopesForUserInWorkspaceParams{UserID: userID, WorkspaceID: wsID}
		resourcesRemoved, removeErr := qtx.RemoveResourceScopesForUserInWorkspace(lockedCtx, resourceScopes)
		if removeErr != nil {
			return fmt.Errorf("remove resource scopes: %w", removeErr)
		}
		if removed+resourcesRemoved == 0 {
			return errNothingRemoved
		}
		return nil
	})
	if errors.Is(err, errNothingRemoved) {
		return &workspacev1.DeleteMemberResponse{}, nil
	}
	if err != nil {
		return nil, err
	}

	return &workspacev1.DeleteMemberResponse{}, nil
}

// ListWorkspaceMembers lists all members of a workspace with pagination
func (s *WorkspaceServer) ListWorkspaceMembers(
	ctx context.Context,
	req *workspacev1.ListWorkspaceMembersRequest,
) (*workspacev1.ListWorkspaceMembersResponse, error) {
	workspaceID, err := parseID("workspace_id", req.GetWorkspaceId())
	if err != nil {
		return nil, err
	}
	if err = authorize(ctx, s.authz, actions.ListWorkspaceMembers, workspaceID); err != nil {
		return nil, err
	}

	pageSize := normalizePageSize(req.GetPageSize())

	cursor, cursorErr := decodePositionCursor(req.GetPageToken())
	if cursorErr != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, publicInvalidPageToken).WithCause(cursorErr)
	}

	memberList, err := s.queries.ListWorkspaceMembersWithUserDetails(
		ctx,
		genDb.ListWorkspaceMembersWithUserDetailsParams{
			EntityID:      workspaceID,
			Limit:         pageSize + 1,
			PageToken:     cursor.ID,
			PageCreatedAt: cursor.CreatedAt,
		},
	)
	if err != nil {
		return nil, fmt.Errorf("list workspace members: %w", err)
	}
	memberList, token := trimPage(
		memberList,
		pageSize,
		func(m genDb.ListWorkspaceMembersWithUserDetailsRow) (uuid.UUID, time.Time) {
			return m.UserID, m.JoinedAt
		},
	)

	var members []*workspacev1.WorkspaceMemberWithUser
	for _, member := range memberList {
		members = append(members, &workspacev1.WorkspaceMemberWithUser{
			WorkspaceId:   member.WorkspaceID.String(),
			UserId:        member.UserID.String(),
			Scopes:        member.Scopes,
			CreatedAt:     timestamppb.New(member.JoinedAt),
			UserName:      derefString(member.Name),
			UserEmail:     member.Email,
			UserAvatarUrl: derefString(member.AvatarUrl),
		})
	}

	return &workspacev1.ListWorkspaceMembersResponse{
		Members:       members,
		NextPageToken: token,
	}, nil
}

// workspaceToProto takes the single-workspace row type; the list queries select the same columns
// and convert to it.
func workspaceToProto(
	ctx context.Context,
	orgs *orgLimits,
	ws genDb.GetWorkspaceByIDQueryRow,
) (*workspacev1.Workspace, error) {
	counts, err := orgs.get(ctx, ws.OrgID)
	if err != nil {
		return nil, err
	}
	own := ownRetention(ws.LogRetentionDays, ws.TraceRetentionDays, ws.MetricRetentionDays)
	effective, err := effectiveRetention(counts, own)
	if err != nil {
		return nil, err
	}
	return &workspacev1.Workspace{
		Id:                 ws.ID.String(),
		OrgId:              ws.OrgID.String(),
		OrgName:            ws.OrgName,
		Name:               ws.Name,
		Description:        derefString(ws.Description),
		CreatedBy:          ws.CreatedBy.String(),
		CreatedAt:          timestamppb.New(ws.CreatedAt),
		UpdatedAt:          timestamppb.New(ws.UpdatedAt),
		Retention:          own,
		EffectiveRetention: effective,
	}, nil
}

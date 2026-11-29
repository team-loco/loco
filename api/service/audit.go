package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/auth"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/tracing"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	"github.com/team-loco/loco/gen/go/loco/audit/v1/auditv1connect"
	"github.com/team-loco/loco/internal/logquery"
	"github.com/team-loco/loco/internal/rpcerr"
)

const auditStreamPollSpan = "audit.stream.poll"

type AuditServer struct {
	db      genDb.DBTX
	queries genDb.Querier
	authz   *authz.Authorizer
	poll    time.Duration
}

func NewAuditServer(db genDb.DBTX, queries genDb.Querier) *AuditServer {
	return &AuditServer{db: db, queries: queries, poll: streamPollInterval, authz: authz.New(queries)}
}

// auditScope is what an audit read may see: one organization's records or, with a nil orgID,
// every organization's and the installation's. showOrigin returns client addresses and user agents.
type auditScope struct {
	orgID      uuid.UUID
	showOrigin bool
}

func (s *AuditServer) ListAudit(
	ctx context.Context,
	req *auditv1.ListAuditRequest,
) (*auditv1.ListAuditResponse, error) {
	query, scope, err := s.auditQuery(ctx, req)
	if err != nil {
		return nil, err
	}
	before, err := decodeEventPosition(req.GetPageToken())
	if err != nil {
		return nil, fieldError("page_token", publicInvalidPageToken, "")
	}
	if req.GetAfterCursor() != "" {
		position, cursorErr := decodeEventPosition(req.GetAfterCursor())
		if cursorErr != nil || position < 0 {
			return nil, fieldError("after_cursor", "invalid event cursor", "")
		}
		query.AfterPosition = new(int64(position))
	}
	pageSize := req.GetPageSize()
	if pageSize == 0 {
		pageSize = defaultEventPage
	}
	position, err := s.queries.GetEventStreamPosition(ctx)
	if err != nil {
		return nil, fmt.Errorf("read stream publication boundary: %w", err)
	}
	total, err := totalCount(ctx, req.GetIncludeTotalCount(), func(ctx context.Context, limit int32) (int64, error) {
		counted := query
		counted.Limit = limit
		return audit.Count(ctx, s.db, counted)
	})
	if err != nil {
		return nil, fmt.Errorf("count audit records: %w", err)
	}
	query.BeforeSeq, query.Limit = int64(before), pageSize+1
	rows, err := audit.List(ctx, s.db, query)
	if err != nil {
		return nil, fmt.Errorf("list audit records: %w", err)
	}
	response := &auditv1.ListAuditResponse{
		Records:      auditRecords(rows, scope),
		TotalCount:   total,
		StreamCursor: eventPosition(position).encode(),
	}
	if req.GetIncludeFacets() {
		faceted := query
		faceted.BeforeSeq, faceted.Limit = 0, totalCountCap+1
		if response.Facets, err = s.facets(ctx, faceted); err != nil {
			return nil, err
		}
	}
	if len(response.GetRecords()) > int(pageSize) {
		response.Records = response.GetRecords()[:pageSize]
		last := response.GetRecords()[len(response.GetRecords())-1]
		response.NextPageToken = eventPosition(last.GetSeq()).encode()
	}
	return response, nil
}

func (s *AuditServer) StreamAudit(
	ctx context.Context,
	req *auditv1.StreamAuditRequest,
	stream auditv1connect.AuditServiceStreamAuditServerStream,
) (err error) {
	scoped := &auditv1.ListAuditRequest{
		OrgId: req.GetOrgId(), InstallationOnly: req.GetInstallationOnly(), WorkspaceId: req.GetWorkspaceId(),
		ResourceId: req.GetResourceId(), EnvironmentId: req.GetEnvironmentId(), StartTime: req.GetStartTime(),
		EndTime: req.GetEndTime(), Query: req.GetQuery(), Actions: req.GetActions(),
	}
	query, scope, err := s.auditQuery(ctx, scoped)
	if err != nil {
		return err
	}
	ctx, stop, err := auth.GuardStream(ctx, func(check context.Context) error {
		current, checkErr := s.authorizeAudit(check, scoped)
		if checkErr != nil {
			return checkErr
		}
		if scope.showOrigin && !current.showOrigin {
			return connect.NewError(connect.CodeAborted, "audit subscription access changed")
		}
		return nil
	})
	if err != nil {
		return err
	}
	defer func() {
		if authErr := stop(); authErr != nil {
			err = authErr
		}
	}()
	position, err := decodeEventPosition(req.GetCursor())
	if err != nil {
		return connect.NewError(connect.CodeInvalidArgument, publicInvalidRequest).WithCause(err)
	}
	// The stream sends only when records arrive; open it for the client before the first one.
	if err = stream.SendHeaders(); err != nil {
		return err
	}
	ticker := time.NewTicker(s.poll)
	defer ticker.Stop()
	for {
		pollCtx, span := tracing.StartLinked(ctx, auditStreamPollSpan)
		query.Stream, query.AfterPosition, query.Limit = true, new(int64(position)), streamBatch
		rows, readErr := audit.List(pollCtx, s.db, query)
		tracing.EndLive(ctx, span, readErr)
		if readErr != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("read audit records for stream: %w", readErr)
		}
		if len(rows) > 0 {
			position = eventPosition(*rows[len(rows)-1].StreamPosition)
			if err = ctx.Err(); err != nil {
				return err
			}
			resp := &auditv1.StreamAuditResponse{Records: auditRecords(rows, scope), Cursor: position.encode()}
			if sendErr := stream.Send(resp); sendErr != nil {
				return sendErr
			}
			if len(rows) == streamBatch {
				continue
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// auditQuery authorizes req and turns its filters into an audit.Query.
func (s *AuditServer) auditQuery(ctx context.Context, req *auditv1.ListAuditRequest) (audit.Query, auditScope, error) {
	filter, err := parseAuditFilter(req)
	if err != nil {
		return audit.Query{}, auditScope{}, err
	}
	scope, err := s.authorizeAudit(ctx, req)
	if err != nil {
		return audit.Query{}, auditScope{}, err
	}
	query := audit.Query{
		OrgID: scope.orgID, InstallationOnly: req.GetInstallationOnly(), Filter: filter, Actions: req.GetActions(),
	}
	if raw := req.GetWorkspaceId(); raw != "" {
		id, idErr := s.auditWorkspace(ctx, scope.orgID, raw)
		if idErr != nil {
			return audit.Query{}, auditScope{}, idErr
		}
		query.WorkspaceID = &id
	}
	if raw := req.GetResourceId(); raw != "" {
		id, idErr := s.auditResource(ctx, scope.orgID, raw)
		if idErr != nil {
			return audit.Query{}, auditScope{}, idErr
		}
		query.ResourceID = &id
	}
	if req.GetEnvironmentId() != "" {
		id, parseErr := parseID("environment_id", req.GetEnvironmentId())
		if parseErr != nil {
			return audit.Query{}, auditScope{}, parseErr
		}
		query.EnvironmentID = &id
	}
	if req.GetStartTime() != nil {
		query.Start = new(req.GetStartTime().AsTime())
	}
	if req.GetEndTime() != nil {
		query.End = new(req.GetEndTime().AsTime())
	}
	return query, scope, nil
}

// authorizeAudit lets an organization's admins and installation readers read its records, and
// installation readers alone read every organization's and the installation's. Client addresses
// and user agents go to the organization's admins and installation admins.
func (s *AuditServer) authorizeAudit(ctx context.Context, req *auditv1.ListAuditRequest) (auditScope, error) {
	narrowed := req.GetWorkspaceId() != "" || req.GetResourceId() != "" || req.GetEnvironmentId() != ""
	if req.GetOrgId() == "" {
		if narrowed {
			return auditScope{}, connect.NewError(
				connect.CodeInvalidArgument, "org_id is required to filter by workspace, resource or environment",
			)
		}
		if err := authorizeSystem(ctx, s.authz, actions.ListInstallationAudit); err != nil {
			return auditScope{}, err
		}
		return auditScope{showOrigin: s.installationAdmin(ctx)}, nil
	}
	if req.GetInstallationOnly() {
		return auditScope{}, connect.NewError(connect.CodeInvalidArgument, "installation_only excludes org_id")
	}
	orgID, err := parseID("org_id", req.GetOrgId())
	if err != nil {
		return auditScope{}, err
	}
	orgErr := authorize(ctx, s.authz, actions.ListOrgAudit, orgID)
	if orgErr == nil {
		return auditScope{orgID: orgID, showOrigin: true}, nil
	}
	if authorizeSystem(ctx, s.authz, actions.ListInstallationAudit) != nil {
		return auditScope{}, orgErr
	}
	return auditScope{orgID: orgID, showOrigin: s.installationAdmin(ctx)}, nil
}

func (s *AuditServer) installationAdmin(ctx context.Context) bool {
	return authorizeSystem(ctx, s.authz, actions.ReadInstallationAuditOrigin) == nil
}

// auditWorkspace parses a workspace filter, which must name a workspace in the organization.
func (s *AuditServer) auditWorkspace(ctx context.Context, orgID uuid.UUID, raw string) (uuid.UUID, error) {
	id, err := parseID("workspace_id", raw)
	if err != nil {
		return uuid.Nil, err
	}
	parent, err := s.queries.GetOrganizationIDByWorkspaceID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, rpcerr.New(connect.CodeNotFound, ErrWorkspaceNotFound)
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("get the organization of workspace %s: %w", id, err)
	}
	if parent != orgID {
		return uuid.Nil, rpcerr.New(connect.CodeNotFound, ErrWorkspaceNotFound)
	}
	return id, nil
}

// auditResource parses a resource filter, which must name a resource in the organization.
func (s *AuditServer) auditResource(ctx context.Context, orgID uuid.UUID, raw string) (uuid.UUID, error) {
	id, err := parseID("resource_id", raw)
	if err != nil {
		return uuid.Nil, err
	}
	parents, err := s.queries.GetWorkspaceOrganizationIDByResourceID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, rpcerr.New(connect.CodeNotFound, ErrResourceNotFound)
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("get the parents of resource %s: %w", id, err)
	}
	if parents.OrgID != orgID {
		return uuid.Nil, rpcerr.New(connect.CodeNotFound, ErrResourceNotFound)
	}
	return id, nil
}

func (s *AuditServer) facets(ctx context.Context, query audit.Query) ([]*auditv1.AuditFacet, error) {
	rows, err := audit.Facets(ctx, s.db, query)
	if err != nil {
		return nil, fmt.Errorf("count audit facets: %w", err)
	}
	var out []*auditv1.AuditFacet
	for _, row := range rows {
		if len(out) == 0 || out[len(out)-1].GetKey() != row.Key {
			out = append(out, &auditv1.AuditFacet{Key: row.Key})
		}
		facet := out[len(out)-1]
		facet.Values = append(facet.Values, &auditv1.AuditFacetValue{Value: row.Value, Count: cappedCount(row.Count)})
	}
	return out, nil
}

func parseAuditFilter(req *auditv1.ListAuditRequest) (logquery.Expr, error) {
	if req.GetStartTime() != nil && req.GetEndTime() != nil &&
		!req.GetStartTime().AsTime().Before(req.GetEndTime().AsTime()) {
		public := connect.NewError(connect.CodeInvalidArgument, "end_time must be after start_time")
		return nil, withDetail(public, &errdetails.BadRequest{
			FieldViolations: []*errdetails.BadRequest_FieldViolation{
				{Field: "end_time", Description: "must be after start_time"},
			},
		})
	}
	filter, err := logquery.Parse(req.GetQuery())
	if err == nil {
		err = audit.ValidateQuery(filter)
	}
	if err != nil {
		return nil, querySyntaxError(err)
	}
	return filter, nil
}

func auditRecords(rows []audit.Entry, scope auditScope) []*auditv1.AuditRecord {
	out := make([]*auditv1.AuditRecord, len(rows))
	for i, row := range rows {
		out[i] = auditRecordProto(row, scope.showOrigin)
	}
	return out
}

func auditRecordProto(e audit.Entry, showOrigin bool) *auditv1.AuditRecord {
	out := &auditv1.AuditRecord{
		Seq:           e.Seq,
		Id:            e.ID.String(),
		Action:        e.Action,
		Outcome:       string(e.Outcome),
		OutcomeReason: derefString(e.OutcomeReason),
		RepeatCount:   e.RepeatCount,
		OrgId:         uuidString(e.OrgID),
		OrgName:       e.OrgName,
		WorkspaceId:   uuidString(e.WorkspaceID),
		ResourceId:    uuidString(e.ResourceID),
		EnvironmentId: uuidString(e.EnvironmentID),
		Target:        &auditv1.Target{Type: derefString(e.TargetType), Id: uuidString(e.TargetID), Name: e.TargetName},
		Principal: &auditv1.Principal{
			Type: string(
				e.PrincipalType,
			),
			Id:    uuidString(e.PrincipalID),
			Name:  e.PrincipalName,
			Email: e.PrincipalEmail,
		},
		Credential: &auditv1.Credential{
			Type: string(e.CredentialType), Id: uuidString(e.CredentialID), Name: e.CredentialName,
		},
		TokenOwnerId:    uuidString(e.TokenOwnerID),
		ActedAsOperator: e.ActedAsOperator,
		RequestId:       derefString(e.RequestID),
		OccurredAt:      timestamppb.New(e.OccurredAt),
	}
	if e.TokenOwnerType != nil {
		out.TokenOwnerType = string(*e.TokenOwnerType)
	}
	if showOrigin {
		out.UserAgent = e.UserAgent
		if e.ClientIp != nil {
			out.ClientIp = e.ClientIp.String()
		}
	}
	var data map[string]any
	if json.Unmarshal(e.Data, &data) == nil {
		if st, err := structpb.NewStruct(data); err == nil {
			out.Data = st
		}
	}
	var changes map[string]audit.Change
	if json.Unmarshal(e.Changes, &changes) == nil && len(changes) > 0 {
		out.Changes = make(map[string]*auditv1.Change, len(changes))
		for field, change := range changes {
			before, beforeErr := structpb.NewValue(change.Before)
			after, afterErr := structpb.NewValue(change.After)
			if beforeErr == nil && afterErr == nil {
				out.Changes[field] = &auditv1.Change{Before: before, After: after}
			}
		}
	}
	return out
}

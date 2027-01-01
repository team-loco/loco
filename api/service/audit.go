package service

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/auth"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/follow"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/pgnotify"
	"github.com/team-loco/loco/api/pkg/tracing"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	"github.com/team-loco/loco/gen/go/loco/audit/v1/auditv1connect"
)

const auditStreamPollSpan = "audit.stream.poll"

type AuditServer struct {
	db       genDb.DBTX
	queries  genDb.Querier
	authz    *authz.Authorizer
	notifier *pgnotify.Notifier
	poll     time.Duration
}

// NewAuditServer streams audit records as notifier wakes it, and polls at the notifier's interval.
func NewAuditServer(db genDb.DBTX, queries genDb.Querier, notifier *pgnotify.Notifier) *AuditServer {
	return &AuditServer{
		db: db, queries: queries, authz: authz.New(queries), notifier: notifier, poll: notifier.PollInterval(),
	}
}

func (s *AuditServer) ListAudit(
	ctx context.Context,
	req *auditv1.ListAuditRequest,
) (*auditv1.ListAuditResponse, error) {
	query, err := s.auditQuery(ctx, req)
	if err != nil {
		return nil, err
	}
	return s.listAudit(ctx, req, query)
}

func (s *AuditServer) listAudit(
	ctx context.Context,
	req *auditv1.ListAuditRequest,
	query audit.Query,
) (*auditv1.ListAuditResponse, error) {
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
	if req.GetFollowCursor() != "" {
		return s.newAuditRecords(ctx, req, query, pageSize)
	}
	followCursor := ""
	// Read before the page: a record saved between the two reads is in both, never in neither.
	if req.GetIncludeFollowCursor() {
		cursor, startErr := follow.Start(ctx, s.db, query.Follow())
		if startErr != nil {
			return nil, fmt.Errorf("start following audit records: %w", startErr)
		}
		followCursor = cursor.Encode()
	}
	position, err := s.queries.GetEventStreamPosition(ctx)
	if err != nil {
		return nil, fmt.Errorf("read stream publication boundary: %w", err)
	}
	total, err := totalCount(ctx, req.GetIncludeTotalCount(), func(ctx context.Context, limit int32) (int64, error) {
		counted := query
		counted.Limit = limit
		return audit.Count(ctx, s.queries, counted)
	})
	if err != nil {
		return nil, fmt.Errorf("count audit records: %w", err)
	}
	query.BeforeSeq, query.Limit = int64(before), pageSize+1
	rows, err := audit.List(ctx, s.queries, query)
	if err != nil {
		return nil, fmt.Errorf("list audit records: %w", err)
	}
	response := &auditv1.ListAuditResponse{
		Records:      auditRecords(rows),
		TotalCount:   total,
		StreamCursor: eventPosition(position).encode(),
		FollowCursor: followCursor,
	}
	if len(response.GetRecords()) > int(pageSize) {
		response.Records = response.GetRecords()[:pageSize]
		last := response.GetRecords()[len(response.GetRecords())-1]
		response.NextPageToken = eventPosition(last.GetSeq()).encode()
	}
	return response, nil
}

// newAuditRecords lists the records query selects among those saved since req's follow_cursor.
func (s *AuditServer) newAuditRecords(
	ctx context.Context,
	req *auditv1.ListAuditRequest,
	query audit.Query,
	pageSize int32,
) (*auditv1.ListAuditResponse, error) {
	next, err := checkNew(ctx, s.db, req, query.Follow(), pageSize)
	if err != nil {
		return nil, err
	}
	response := &auditv1.ListAuditResponse{FollowCursor: next.Cursor.Encode(), Reload: next.Reload, More: next.More}
	if len(next.Seqs) == 0 {
		return response, nil
	}
	query.Seqs, query.Limit = next.Seqs[:min(len(next.Seqs), int(pageSize))], pageSize
	// A cached plan reads the scope's history for a handful of seqs.
	queries := genDb.New(plannedPerCall{s.db})
	rows, err := audit.List(ctx, queries, query)
	if err != nil {
		return nil, fmt.Errorf("list new audit records: %w", err)
	}
	response.Records = auditRecords(rows)
	response.TotalCount, err = totalCount(ctx, req.GetIncludeTotalCount(),
		func(ctx context.Context, limit int32) (int64, error) {
			query.Seqs, query.Limit = next.Seqs, limit
			return audit.Count(ctx, queries, query)
		})
	if err != nil {
		return nil, fmt.Errorf("count new audit records: %w", err)
	}
	return response, nil
}

func (s *AuditServer) StreamAudit(
	ctx context.Context,
	req *auditv1.StreamAuditRequest,
	stream auditv1connect.AuditServiceStreamAuditServerStream,
) (err error) {
	scoped := &auditv1.ListAuditRequest{
		OrgId: req.GetOrgId(), WorkspaceId: req.GetWorkspaceId(),
		ResourceId: req.GetResourceId(), EnvironmentId: req.GetEnvironmentId(), StartTime: req.GetStartTime(),
		EndTime: req.GetEndTime(), Actions: req.GetActions(), ActorId: req.GetActorId(),
		ActorType: req.GetActorType(), RequestId: req.GetRequestId(), TargetId: req.GetTargetId(),
	}
	query, err := s.auditQuery(ctx, scoped)
	if err != nil {
		return err
	}
	return s.streamAudit(ctx, req.GetCursor(), query, func(check context.Context) error {
		_, err := s.authorizeAudit(check, scoped)
		return err
	}, stream.SendHeaders, func(records []*auditv1.AuditRecord, cursor string) error {
		return stream.Send(&auditv1.StreamAuditResponse{Records: records, Cursor: cursor})
	})
}

func (s *AuditServer) streamAudit(
	ctx context.Context,
	cursor string,
	query audit.Query,
	authorize func(context.Context) error,
	sendHeaders func() error,
	send func([]*auditv1.AuditRecord, string) error,
) (err error) {
	ctx, stop, err := auth.GuardStream(ctx, authorize)
	if err != nil {
		return err
	}
	defer func() {
		if authErr := stop(); authErr != nil {
			err = authErr
		}
	}()
	position, err := decodeEventPosition(cursor)
	if err != nil {
		return connect.NewError(connect.CodeInvalidArgument, publicInvalidRequest).WithCause(err)
	}
	listener := s.notifier.Listen(query.StreamKey())
	defer listener.Close()
	// The stream sends only when records arrive; open it for the client before the first one.
	if err = sendHeaders(); err != nil {
		return err
	}
	ticker := time.NewTicker(s.poll)
	defer ticker.Stop()
	for {
		pollCtx, span := tracing.StartLinked(ctx, auditStreamPollSpan)
		query.Stream, query.AfterPosition, query.Limit = true, new(int64(position)), streamBatch
		rows, readErr := audit.List(pollCtx, s.queries, query)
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
			if sendErr := send(auditRecords(rows), position.encode()); sendErr != nil {
				return sendErr
			}
			if len(rows) == streamBatch {
				continue
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-listener.Wake():
		case <-ticker.C:
		}
	}
}

// auditQuery authorizes req and turns its filters into an audit.Query. Workspace, resource and
// environment filters match the scope records stored, so records of deleted ones stay readable.
func (s *AuditServer) auditQuery(ctx context.Context, req *auditv1.ListAuditRequest) (audit.Query, error) {
	if err := validateAuditTimeRange(req); err != nil {
		return audit.Query{}, err
	}
	orgID, err := s.authorizeAudit(ctx, req)
	if err != nil {
		return audit.Query{}, err
	}
	return auditFilters(req, orgID, false)
}

func auditFilters(req *auditv1.ListAuditRequest, orgID uuid.UUID, installationOnly bool) (audit.Query, error) {
	if err := validateAuditTimeRange(req); err != nil {
		return audit.Query{}, err
	}
	query := audit.Query{
		OrgID: orgID, InstallationOnly: installationOnly, Actions: req.GetActions(),
		ActorType: req.GetActorType(), RequestID: req.GetRequestId(),
	}
	for _, scope := range []struct {
		field, raw string
		into       **uuid.UUID
	}{
		{"actor_id", req.GetActorId(), &query.ActorID},
		{"target_id", req.GetTargetId(), &query.TargetID},
		{"workspace_id", req.GetWorkspaceId(), &query.WorkspaceID},
		{"resource_id", req.GetResourceId(), &query.ResourceID},
		{"environment_id", req.GetEnvironmentId(), &query.EnvironmentID},
	} {
		if scope.raw == "" {
			continue
		}
		id, parseErr := parseID(scope.field, scope.raw)
		if parseErr != nil {
			return audit.Query{}, parseErr
		}
		*scope.into = &id
	}
	if req.GetStartTime() != nil {
		query.Start = new(req.GetStartTime().AsTime())
	}
	if req.GetEndTime() != nil {
		query.End = new(req.GetEndTime().AsTime())
	}
	return query, nil
}

// authorizeAudit keeps installation operators able to read one named organization.
// Every reader is an admin, so records carry their client address and user agent.
func (s *AuditServer) authorizeAudit(ctx context.Context, req *auditv1.ListAuditRequest) (uuid.UUID, error) {
	orgID, err := parseID("org_id", req.GetOrgId())
	if err != nil {
		return uuid.Nil, err
	}
	if orgID == uuid.Nil {
		return uuid.Nil, fieldError("org_id", "organization ID must not be nil", "")
	}
	orgErr := authorize(ctx, s.authz, actions.ListOrgAudit, orgID)
	if orgErr != nil && authorizeSystem(ctx, s.authz, actions.ListInstallationAudit) != nil {
		return uuid.Nil, orgErr
	}
	return orgID, nil
}

func validateAuditTimeRange(req *auditv1.ListAuditRequest) error {
	bounded := req.GetStartTime() != nil && req.GetEndTime() != nil
	if bounded && !req.GetStartTime().AsTime().Before(req.GetEndTime().AsTime()) {
		public := connect.NewError(connect.CodeInvalidArgument, "end_time must be after start_time")
		return withDetail(public, &errdetails.BadRequest{
			FieldViolations: []*errdetails.BadRequest_FieldViolation{
				{Field: "end_time", Description: "must be after start_time"},
			},
		})
	}
	return nil
}

func auditRecords(rows []audit.Entry) []*auditv1.AuditRecord {
	out := make([]*auditv1.AuditRecord, len(rows))
	for i, row := range rows {
		out[i] = auditRecordProto(row)
	}
	return out
}

func auditRecordProto(e audit.Entry) *auditv1.AuditRecord {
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
		UserAgent:       e.UserAgent,
		RequestId:       derefString(e.RequestID),
		OccurredAt:      timestamppb.New(e.OccurredAt),
	}
	if e.TokenOwnerType != nil {
		out.TokenOwnerType = string(*e.TokenOwnerType)
	}
	if e.ClientIp != nil {
		out.ClientIp = e.ClientIp.String()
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

// principalSnapshot decodes a principal from the audit_principals view.
func principalSnapshot(raw []byte) (*auditv1.PrincipalSnapshot, error) {
	snapshot := &auditv1.PrincipalSnapshot{}
	if err := protojson.Unmarshal(raw, snapshot); err != nil {
		return nil, fmt.Errorf("decode principal snapshot: %w", err)
	}
	return snapshot, nil
}

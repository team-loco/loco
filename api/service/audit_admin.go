package service

import (
	"context"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz/actions"
	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"
	"github.com/team-loco/loco/gen/go/loco/admin/v1/adminv1connect"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
)

type AuditAdminServer struct{ reader *AuditServer }

func NewAuditAdminServer(reader *AuditServer) *AuditAdminServer {
	return &AuditAdminServer{reader: reader}
}

func (s *AuditAdminServer) authorize(ctx context.Context) error {
	return authorizeSystem(ctx, s.reader.authz, actions.ListInstallationAudit)
}

func (s *AuditAdminServer) query(
	ctx context.Context,
	req *auditv1.ListAuditRequest,
	installationOnly bool,
) (audit.Query, error) {
	if err := s.authorize(ctx); err != nil {
		return audit.Query{}, err
	}
	if installationOnly && req.GetOrgId() != "" {
		return audit.Query{}, connect.NewError(connect.CodeInvalidArgument, "installation_only excludes org_id")
	}
	orgID := uuid.Nil
	if req.GetOrgId() != "" {
		id, err := parseID("org_id", req.GetOrgId())
		if err != nil {
			return audit.Query{}, err
		}
		orgID = id
	}
	return auditFilters(req, orgID, installationOnly)
}

func (s *AuditAdminServer) ListAudit(
	ctx context.Context,
	req *adminv1.ListAuditRequest,
) (*adminv1.ListAuditResponse, error) {
	scoped := &auditv1.ListAuditRequest{
		OrgId:               req.GetOrgId(),
		WorkspaceId:         req.GetWorkspaceId(),
		ResourceId:          req.GetResourceId(),
		EnvironmentId:       req.GetEnvironmentId(),
		StartTime:           req.GetStartTime(),
		EndTime:             req.GetEndTime(),
		Actions:             req.GetActions(),
		ActorId:             req.GetActorId(),
		ActorType:           req.GetActorType(),
		RequestId:           req.GetRequestId(),
		TargetId:            req.GetTargetId(),
		PageSize:            req.GetPageSize(),
		PageToken:           req.GetPageToken(),
		AfterCursor:         req.GetAfterCursor(),
		IncludeTotalCount:   req.GetIncludeTotalCount(),
		FollowCursor:        req.GetFollowCursor(),
		IncludeFollowCursor: req.GetIncludeFollowCursor(),
	}
	query, err := s.query(ctx, scoped, req.GetInstallationOnly())
	if err != nil {
		return nil, err
	}
	page, err := s.reader.listAudit(ctx, scoped, query)
	if err != nil {
		return nil, err
	}
	return &adminv1.ListAuditResponse{
		Records:       page.GetRecords(),
		NextPageToken: page.GetNextPageToken(),
		TotalCount:    page.GetTotalCount(),
		StreamCursor:  page.GetStreamCursor(),
		FollowCursor:  page.GetFollowCursor(),
		Reload:        page.GetReload(),
		More:          page.GetMore(),
	}, nil
}

func (s *AuditAdminServer) StreamAudit(
	ctx context.Context,
	req *adminv1.StreamAuditRequest,
	stream adminv1connect.AuditAdminServiceStreamAuditServerStream,
) error {
	scoped := &auditv1.ListAuditRequest{
		OrgId:         req.GetOrgId(),
		WorkspaceId:   req.GetWorkspaceId(),
		ResourceId:    req.GetResourceId(),
		EnvironmentId: req.GetEnvironmentId(),
		StartTime:     req.GetStartTime(),
		EndTime:       req.GetEndTime(),
		Actions:       req.GetActions(),
		ActorId:       req.GetActorId(),
		ActorType:     req.GetActorType(),
		RequestId:     req.GetRequestId(),
		TargetId:      req.GetTargetId(),
	}
	query, err := s.query(ctx, scoped, req.GetInstallationOnly())
	if err != nil {
		return err
	}
	return s.reader.streamAudit(
		ctx,
		req.GetCursor(),
		query,
		s.authorize,
		stream.SendHeaders,
		func(records []*auditv1.AuditRecord, cursor string) error {
			return stream.Send(&adminv1.StreamAuditResponse{Records: records, Cursor: cursor})
		},
	)
}

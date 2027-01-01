package service

import (
	"context"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"
	"github.com/team-loco/loco/gen/go/loco/admin/v1/adminv1connect"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/pgnotify"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
)

type EventAdminServer struct {
	eventReader
	authz *authz.Authorizer
}

func NewEventAdminServer(db genDb.DBTX, queries genDb.Querier, notifier *pgnotify.Notifier) *EventAdminServer {
	reader := eventReader{db: db, queries: queries, notifier: notifier, poll: notifier.PollInterval()}
	return &EventAdminServer{
		eventReader: reader,
		authz:       authz.New(queries),
	}
}

func (s *EventAdminServer) ListEvents(
	ctx context.Context,
	req *adminv1.ListEventsRequest,
) (*adminv1.ListEventsResponse, error) {
	if err := authorizeSystem(ctx, s.authz, actions.ListInstallationEvents); err != nil {
		return nil, err
	}
	if err := validateEventRange(req); err != nil {
		return nil, err
	}
	query, err := adminEventQuery(req)
	if err != nil {
		return nil, err
	}
	page, err := s.listPage(ctx, req, query)
	if err != nil {
		return nil, err
	}
	return &adminv1.ListEventsResponse{
		Events:        page.GetEvents(),
		NextPageToken: page.GetNextPageToken(),
		TotalCount:    page.GetTotalCount(),
		Facets:        page.GetFacets(),
		StreamCursor:  page.GetStreamCursor(),
		FollowCursor:  page.GetFollowCursor(),
		Reload:        page.GetReload(),
		More:          page.GetMore(),
	}, nil
}

func (s *EventAdminServer) StreamEvents(
	ctx context.Context, req *adminv1.StreamEventsRequest,
	stream adminv1connect.EventAdminServiceStreamEventsServerStream,
) error {
	if err := authorizeSystem(ctx, s.authz, actions.ListInstallationEvents); err != nil {
		return err
	}
	scoped := &adminv1.ListEventsRequest{
		OrgId:            req.GetOrgId(),
		WorkspaceId:      req.GetWorkspaceId(),
		ResourceId:       req.GetResourceId(),
		EnvironmentId:    req.GetEnvironmentId(),
		InstallationOnly: req.GetInstallationOnly(),
		StartTime:        req.GetStartTime(),
		EndTime:          req.GetEndTime(),
		Filter:           req.GetFilter(),
		Types:            req.GetTypes(),
		ResourceIds:      req.GetResourceIds(),
		DeploymentId:     req.GetDeploymentId(),
	}
	if err := validateEventRange(scoped); err != nil {
		return err
	}
	query, err := adminEventQuery(scoped)
	if err != nil {
		return err
	}
	return s.streamEvents(ctx, query, req.GetCursor(), eventStream{
		sendHeaders: stream.SendHeaders,
		send: func(entries []*eventv1.Event, cursor string) error {
			return stream.Send(&adminv1.StreamEventsResponse{Events: entries, Cursor: cursor})
		},
	}, func(check context.Context) error {
		return authorizeSystem(check, s.authz, actions.ListInstallationEvents)
	})
}

func adminEventQuery(req *adminv1.ListEventsRequest) (events.Query, error) {
	if req.GetInstallationOnly() && req.GetOrgId() != "" {
		return events.Query{}, connect.NewError(connect.CodeInvalidArgument, "installation_only excludes org_id")
	}
	if req.GetResourceId() != "" && len(req.GetResourceIds()) > 0 {
		return events.Query{}, connect.NewError(
			connect.CodeInvalidArgument,
			"set resource_id or resource_ids, not both",
		)
	}
	query := events.Query{InstallationOnly: req.GetInstallationOnly()}
	org, err := optionalEventID("org_id", req.GetOrgId())
	if err != nil {
		return events.Query{}, err
	}
	if org != nil {
		query.OrgID = *org
	}
	query.WorkspaceID, err = optionalEventID("workspace_id", req.GetWorkspaceId())
	if err != nil {
		return events.Query{}, err
	}
	query.ResourceID, err = optionalEventID("resource_id", req.GetResourceId())
	if err != nil {
		return events.Query{}, err
	}
	query.ResourceIDs, err = parseIDs("resource_ids", req.GetResourceIds())
	if err != nil {
		return events.Query{}, err
	}
	return eventQuery(req, query)
}

func optionalEventID(field, raw string) (*uuid.UUID, error) {
	if raw == "" {
		return nil, nil
	}
	id, err := parseID(field, raw)
	if err != nil {
		return nil, err
	}
	return &id, nil
}

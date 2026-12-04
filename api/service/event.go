package service

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/team-loco/loco/api/auth"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/authz/actions"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/tracing"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
	"github.com/team-loco/loco/gen/go/loco/event/v1/eventv1connect"
	"github.com/team-loco/loco/internal/rpcerr"
)

const (
	defaultEventPage    = 100
	streamBatch         = 500
	streamPollInterval  = time.Second
	eventStreamPollSpan = "events.stream.poll"
	cursorBytes         = 8
)

var ErrInvalidCursor = errors.New("invalid event cursor")

// eventPosition is an event's stream position or seq, as the opaque token clients send back.
type eventPosition int64

func (p eventPosition) encode() string {
	buf := make([]byte, 0, cursorBytes)
	buf = binary.BigEndian.AppendUint64(buf, uint64(p))
	return base64.RawURLEncoding.EncodeToString(buf)
}

func decodeEventPosition(cursor string) (eventPosition, error) {
	if cursor == "" {
		return eventPosition(0), nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || len(raw) != cursorBytes {
		return eventPosition(0), ErrInvalidCursor
	}
	return eventPosition(binary.BigEndian.Uint64(raw)), nil
}

type EventServer struct {
	db      genDb.DBTX
	queries genDb.Querier
	authz   *authz.Authorizer
	poll    time.Duration
}

func NewEventServer(db genDb.DBTX, queries genDb.Querier) *EventServer {
	return &EventServer{db: db, queries: queries, poll: streamPollInterval, authz: authz.New(queries)}
}

func uuidString(id *uuid.UUID) string {
	if id == nil {
		return ""
	}
	return id.String()
}

func eventToProto(e genDb.Event) *eventv1.Event {
	out := &eventv1.Event{
		Seq:           e.Seq,
		Id:            e.ID.String(),
		Type:          e.Type,
		OrgId:         uuidString(e.OrgID),
		WorkspaceId:   uuidString(e.WorkspaceID),
		ResourceId:    uuidString(e.ResourceID),
		EnvironmentId: uuidString(e.EnvironmentID),
		DeploymentId:  uuidString(e.DeploymentID),
		Producer:      &eventv1.Producer{Type: string(e.ProducerType), Id: uuidString(e.ProducerID)},
		SubjectType:   derefString(e.SubjectType),
		SubjectId:     uuidString(e.SubjectID),
		Reason:        e.Reason,
		Message:       e.Message,
		RequestId:     derefString(e.RequestID),
		OccurredAt:    timestamppb.New(e.OccurredAt),
		RecordedAt:    timestamppb.New(e.RecordedAt),
	}
	var data map[string]any
	if err := json.Unmarshal(e.Data, &data); err == nil {
		if st, stErr := structpb.NewStruct(data); stErr == nil {
			out.Data = st
		}
	}
	return out
}

func (s *EventServer) ListEvents(
	ctx context.Context,
	req *eventv1.ListEventsRequest,
) (*eventv1.ListEventsResponse, error) {
	if err := validateEventRange(req); err != nil {
		return nil, err
	}
	scope, err := s.authorizeListScope(ctx, req)
	if err != nil {
		return nil, err
	}
	before, err := decodeEventPosition(req.GetPageToken())
	if err != nil {
		return nil, fieldError("page_token", publicInvalidPageToken, "")
	}
	pageSize := req.GetPageSize()
	if pageSize == 0 {
		pageSize = defaultEventPage
	}
	query, err := eventQuery(req, scope)
	if err != nil {
		return nil, err
	}
	position, err := s.queries.GetEventStreamPosition(ctx)
	if err != nil {
		return nil, fmt.Errorf("read event publication boundary: %w", err)
	}
	total, err := totalCount(ctx, req.GetIncludeTotalCount(), func(ctx context.Context, limit int32) (int64, error) {
		counted := query
		counted.Limit = limit
		return events.Count(ctx, s.db, counted)
	})
	if err != nil {
		return nil, fmt.Errorf("count audit events: %w", err)
	}
	query.BeforeSeq = int64(before)
	query.Limit = pageSize + 1
	rows, err := s.listEvents(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list audit events: %w", err)
	}
	response := &eventv1.ListEventsResponse{
		Events:       rows,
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
	if len(rows) > int(pageSize) {
		response.Events = rows[:pageSize]
		response.NextPageToken = eventPosition(response.GetEvents()[len(response.GetEvents())-1].GetSeq()).encode()
	}
	return response, nil
}

func (s *EventServer) facets(ctx context.Context, query events.Query) ([]*eventv1.EventFacet, error) {
	rows, err := events.Facets(ctx, s.db, query)
	if err != nil {
		return nil, fmt.Errorf("count event facets: %w", err)
	}
	var out []*eventv1.EventFacet
	for _, row := range rows {
		if len(out) == 0 || out[len(out)-1].GetKey() != row.Key {
			out = append(out, &eventv1.EventFacet{Key: row.Key})
		}
		facet := out[len(out)-1]
		facet.Values = append(facet.Values, &eventv1.EventFacetValue{Value: row.Value, Count: cappedCount(row.Count)})
	}
	return out, nil
}

type eventScopeKind int

const (
	eventScopeOrg eventScopeKind = iota
	eventScopeWorkspace
	eventScopeResource
)

type eventScope struct {
	kind        eventScopeKind
	orgID       uuid.UUID
	workspaceID uuid.UUID
	resourceID  uuid.UUID
	// resourceIDs, when set, narrows a workspace scope to the resources the caller can list.
	resourceIDs   []uuid.UUID
	resourcesOnly bool
}

// readableResourceGrants are the workspace resources readable through direct grants.
func (s *EventServer) readableResourceGrants(
	ctx context.Context,
	workspaceID uuid.UUID,
) ([]uuid.UUID, error) {
	p, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	granted := grantedResourceIDs(p.Scopes)
	if len(granted) == 0 {
		return nil, nil
	}
	rows, err := s.queries.ListWorkspaceResourceSlugs(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list the resources of workspace %s: %w", workspaceID, err)
	}
	var readable []uuid.UUID
	for _, row := range rows {
		if !slices.Contains(granted, row.ID) {
			continue
		}
		if authorize(ctx, s.authz, actions.ListResourceAuditEvents, row.ID) == nil ||
			authorize(ctx, s.authz, actions.ListResourceAuditAdminEvents, row.ID) == nil {
			readable = append(readable, row.ID)
		}
	}
	return readable, nil
}

// narrowsBelowOrganization reports whether the request filters by workspace or resource.
func narrowsBelowOrganization(req *eventv1.ListEventsRequest) bool {
	return req.GetWorkspaceId() != "" || req.GetResourceId() != "" || len(req.GetResourceIds()) > 0
}

// authorizeListScope authorizes a ListEvents. A request without an organization lists every
// organization's events and the installation's, which needs system read; so does the whole log
// of one organization, for a caller who is not its admin. Streams use the same authorization.
func (s *EventServer) authorizeListScope(ctx context.Context, req *eventv1.ListEventsRequest) (eventScope, error) {
	if req.GetClusterId() != "" {
		if err := authorizeSystem(ctx, s.authz, actions.ListInstallationEvents); err != nil {
			return eventScope{}, err
		}
	}
	if req.GetOrgId() == "" {
		if narrowsBelowOrganization(req) {
			return eventScope{}, connect.NewError(
				connect.CodeInvalidArgument,
				"org_id is required to filter by workspace or resource",
			)
		}
		return eventScope{kind: eventScopeOrg}, authorizeSystem(ctx, s.authz, actions.ListInstallationEvents)
	}
	if req.GetInstallationOnly() {
		return eventScope{}, connect.NewError(connect.CodeInvalidArgument, "installation_only excludes org_id")
	}
	scope, err := s.authorizeEventScope(ctx, req, actions.ListWorkspaceAuditEvents)
	if err == nil || narrowsBelowOrganization(req) {
		return scope, err
	}
	if authorizeSystem(ctx, s.authz, actions.ListInstallationEvents) != nil {
		return scope, err
	}
	return eventScope{kind: eventScopeOrg, orgID: uuid.MustParse(req.GetOrgId())}, nil
}

func (s *EventServer) authorizeEventScope(
	ctx context.Context,
	req *eventv1.ListEventsRequest,
	workspaceAction actions.Action,
) (eventScope, error) {
	orgID, err := parseID("org_id", req.GetOrgId())
	if err != nil {
		return eventScope{}, err
	}
	if req.GetResourceId() != "" {
		if len(req.GetResourceIds()) > 0 {
			return eventScope{}, connect.NewError(
				connect.CodeInvalidArgument,
				"set resource_id or resource_ids, not both",
			)
		}
		resourceID, err := parseID("resource_id", req.GetResourceId())
		if err != nil {
			return eventScope{}, err
		}
		readErr := authorize(ctx, s.authz, actions.ListResourceAuditEvents, resourceID)
		if readErr != nil {
			if adminErr := authorize(ctx, s.authz, actions.ListResourceAuditAdminEvents, resourceID); adminErr != nil {
				return eventScope{}, readErr
			}
		}
		parents, err := s.queries.GetWorkspaceOrganizationIDByResourceID(ctx, resourceID)
		if errors.Is(err, pgx.ErrNoRows) {
			return eventScope{}, rpcerr.New(connect.CodeNotFound, ErrResourceNotFound)
		}
		if err != nil {
			return eventScope{}, fmt.Errorf("get the parents of resource %s: %w", resourceID, err)
		}
		if parents.OrgID != orgID ||
			(req.GetWorkspaceId() != "" && parents.WorkspaceID.String() != req.GetWorkspaceId()) {
			return eventScope{}, rpcerr.New(connect.CodeNotFound, ErrResourceNotFound)
		}
		return eventScope{
			kind:        eventScopeResource,
			orgID:       orgID,
			workspaceID: parents.WorkspaceID,
			resourceID:  resourceID,
		}, nil
	}
	if req.GetWorkspaceId() != "" {
		workspaceID, err := parseID("workspace_id", req.GetWorkspaceId())
		if err != nil {
			return eventScope{}, err
		}
		requested, err := parseIDs("resource_ids", req.GetResourceIds())
		if err != nil {
			return eventScope{}, err
		}
		denied := authorize(ctx, s.authz, workspaceAction, workspaceID)
		resources := requested
		resourcesOnly := false
		if denied != nil {
			if !req.GetReadableResources() {
				return eventScope{}, denied
			}
			resourcesOnly = true
			workspaceReadable := authorize(ctx, s.authz, actions.ListResources, workspaceID) == nil
			if !workspaceReadable {
				readable, readErr := s.readableResourceGrants(ctx, workspaceID)
				if readErr != nil {
					return eventScope{}, readErr
				}
				if len(readable) == 0 {
					return eventScope{}, denied
				}
				resources = readable
				if requested != nil {
					resources = slices.DeleteFunc(
						readable,
						func(id uuid.UUID) bool { return !slices.Contains(requested, id) },
					)
				}
			}
		}
		parent, err := s.queries.GetOrganizationIDByWorkspaceID(ctx, workspaceID)
		if errors.Is(err, pgx.ErrNoRows) {
			return eventScope{}, rpcerr.New(connect.CodeNotFound, ErrWorkspaceNotFound)
		}
		if err != nil {
			return eventScope{}, fmt.Errorf("get the organization of workspace %s: %w", workspaceID, err)
		}
		if parent != orgID {
			return eventScope{}, rpcerr.New(connect.CodeNotFound, ErrWorkspaceNotFound)
		}
		return eventScope{
			kind:          eventScopeWorkspace,
			orgID:         orgID,
			workspaceID:   workspaceID,
			resourceIDs:   resources,
			resourcesOnly: resourcesOnly,
		}, nil
	}
	if err := authorize(ctx, s.authz, actions.ListOrgAuditEvents, orgID); err != nil {
		return eventScope{}, err
	}
	return eventScope{kind: eventScopeOrg, orgID: orgID}, nil
}

func (s *EventServer) listEvents(ctx context.Context, query events.Query) ([]*eventv1.Event, error) {
	rows, err := events.List(ctx, s.db, query)
	if err != nil {
		return nil, err
	}
	return entriesProto(rows)
}

func entriesProto(rows []events.Entry) ([]*eventv1.Event, error) {
	out := make([]*eventv1.Event, len(rows))
	for i, row := range rows {
		out[i] = eventToProto(row.Event)
		out[i].Title, out[i].Severity, out[i].Region = row.Title, row.Severity, row.Region
		out[i].OrgName = row.OrgName
		if row.Initiator == nil {
			continue
		}
		initiator, err := principalSnapshot(row.Initiator)
		if err != nil {
			return nil, fmt.Errorf("decode initiator of event %s: %w", row.ID, err)
		}
		out[i].Initiator = initiator
	}
	return out, nil
}

func (s *EventServer) StreamEvents(
	ctx context.Context,
	req *eventv1.StreamEventsRequest,
	stream eventv1connect.EventServiceStreamEventsServerStream,
) (err error) {
	scoped := &eventv1.ListEventsRequest{
		OrgId: req.GetOrgId(), WorkspaceId: req.GetWorkspaceId(), ResourceId: req.GetResourceId(),
		EnvironmentId: req.GetEnvironmentId(), InstallationOnly: req.GetInstallationOnly(),
		StartTime: req.GetStartTime(), EndTime: req.GetEndTime(), Filter: req.GetFilter(),
		Types: req.GetTypes(), ReadableResources: req.GetReadableResources(), ResourceIds: req.GetResourceIds(),
		DeploymentId: req.GetDeploymentId(), ClusterId: req.GetClusterId(),
	}
	if err = validateEventRange(scoped); err != nil {
		return err
	}
	scope, err := s.authorizeListScope(ctx, scoped)
	if err != nil {
		return err
	}
	query, err := eventQuery(scoped, scope)
	if err != nil {
		return err
	}
	ctx, stop, err := auth.GuardStream(ctx, func(check context.Context) error {
		current, checkErr := s.authorizeListScope(check, scoped)
		if checkErr != nil {
			return checkErr
		}
		if eventScopeNarrowed(scope, current) {
			return connect.NewError(connect.CodeAborted, "event subscription access changed")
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
	// The stream sends only when events arrive; open it for the client before the first one.
	if err = stream.SendHeaders(); err != nil {
		return err
	}
	ticker := time.NewTicker(s.poll)
	defer ticker.Stop()
	for {
		pollCtx, span := tracing.StartLinked(ctx, eventStreamPollSpan)
		query.Stream, query.AfterPosition, query.Limit = true, new(int64(position)), streamBatch
		rows, readErr := events.List(pollCtx, s.db, query)
		err = readErr
		tracing.EndLive(ctx, span, err)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("read events for stream: %w", err)
		}
		if len(rows) > 0 {
			position = eventPosition(*rows[len(rows)-1].StreamPosition)
			streamed, convertErr := entriesProto(rows)
			if convertErr != nil {
				return convertErr
			}
			resp := &eventv1.StreamEventsResponse{Events: streamed, Cursor: position.encode()}
			if err = ctx.Err(); err != nil {
				return err
			}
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

// A nil resource set grants every resource; an empty non-nil set grants none.
func eventScopeNarrowed(previous, current eventScope) bool {
	if current.resourcesOnly && !previous.resourcesOnly {
		return true
	}
	if current.resourceIDs == nil {
		return false
	}
	if previous.resourceIDs == nil {
		return true
	}
	if slices.Equal(previous.resourceIDs, current.resourceIDs) {
		return false
	}
	allowed := make(map[uuid.UUID]bool, len(current.resourceIDs))
	for _, id := range current.resourceIDs {
		allowed[id] = true
	}
	for _, id := range previous.resourceIDs {
		if !allowed[id] {
			return true
		}
	}
	return false
}

func validateEventRange(req *eventv1.ListEventsRequest) error {
	if req.GetStartTime() != nil && req.GetEndTime() != nil &&
		!req.GetStartTime().AsTime().Before(req.GetEndTime().AsTime()) {
		public := connect.NewError(connect.CodeInvalidArgument, "end_time must be after start_time")
		return withDetail(public, &errdetails.BadRequest{
			FieldViolations: []*errdetails.BadRequest_FieldViolation{
				{Field: "end_time", Description: "must be after start_time"},
			},
		})
	}
	return nil
}

func eventQuery(req *eventv1.ListEventsRequest, scope eventScope) (events.Query, error) {
	query := events.Query{
		OrgID: scope.orgID, InstallationOnly: req.GetInstallationOnly(), Types: req.GetTypes(),
		Filter: eventFilter(req.GetFilter()),
	}
	if req.GetClusterId() != "" {
		id, err := parseID("cluster_id", req.GetClusterId())
		if err != nil {
			return events.Query{}, err
		}
		query.ClusterID = &id
	}
	if req.GetAfterCursor() != "" {
		position, err := decodeEventPosition(req.GetAfterCursor())
		if err != nil || position < 0 {
			return events.Query{}, fieldError(
				"after_cursor",
				"invalid event cursor",
				"",
			)
		}
		query.AfterPosition = new(int64(position))
	}
	if scope.kind != eventScopeOrg {
		query.WorkspaceID = &scope.workspaceID
	}
	if scope.kind == eventScopeResource {
		query.ResourceID = &scope.resourceID
	}
	query.ResourceIDs = scope.resourceIDs
	query.ResourcesOnly = scope.resourcesOnly
	if req.GetEnvironmentId() != "" {
		id, err := parseID("environment_id", req.GetEnvironmentId())
		if err != nil {
			return events.Query{}, err
		}
		query.EnvironmentID = &id
	}
	if req.GetDeploymentId() != "" {
		id, err := parseID("deployment_id", req.GetDeploymentId())
		if err != nil {
			return events.Query{}, err
		}
		query.DeploymentID = &id
	}
	if req.GetStartTime() != nil {
		query.Start = new(req.GetStartTime().AsTime())
	}
	if req.GetEndTime() != nil {
		query.End = new(req.GetEndTime().AsTime())
	}
	return query, nil
}

func eventFilter(f *eventv1.EventFilter) events.Filter {
	return events.Filter{
		Types: f.GetTypes(), Severities: f.GetSeverities(), Regions: f.GetRegions(), Reasons: f.GetReasons(),
		Producers: f.GetProducers(), Resources: f.GetResources(), RequestID: f.GetRequestId(), Query: f.GetQuery(),
	}
}

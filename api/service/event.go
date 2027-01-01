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
	"github.com/team-loco/loco/api/follow"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/pgnotify"
	"github.com/team-loco/loco/api/pkg/tracing"
	eventv1 "github.com/team-loco/loco/gen/go/loco/event/v1"
	"github.com/team-loco/loco/gen/go/loco/event/v1/eventv1connect"
	"github.com/team-loco/loco/internal/rpcerr"
)

const (
	defaultEventPage    = 100
	streamBatch         = 500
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

type eventReader struct {
	db       genDb.DBTX
	queries  genDb.Querier
	notifier *pgnotify.Notifier
	poll     time.Duration
}

type EventServer struct {
	eventReader
	authz *authz.Authorizer
}

// NewEventServer streams events as notifier wakes it, and polls at the notifier's interval.
func NewEventServer(db genDb.DBTX, queries genDb.Querier, notifier *pgnotify.Notifier) *EventServer {
	reader := eventReader{db: db, queries: queries, notifier: notifier, poll: notifier.PollInterval()}
	return &EventServer{
		eventReader: reader,
		authz:       authz.New(queries),
	}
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
	query, err := eventQuery(req, scope.query())
	if err != nil {
		return nil, err
	}
	return s.listPage(ctx, req, query)
}

// Both public list requests share filtering and pagination semantics.
type eventReadRequest interface {
	GetStartTime() *timestamppb.Timestamp
	GetEndTime() *timestamppb.Timestamp
	GetEnvironmentId() string
	GetDeploymentId() string
	GetTypes() []string
	GetFilter() *eventv1.EventFilter
	GetAfterCursor() string
	GetPageToken() string
	GetPageSize() int32
	GetIncludeTotalCount() bool
	GetIncludeFacets() bool
	GetFollowCursor() string
	GetIncludeFollowCursor() bool
}

func (s *eventReader) listPage(
	ctx context.Context,
	req eventReadRequest,
	query events.Query,
) (*eventv1.ListEventsResponse, error) {
	before, err := decodeEventPosition(req.GetPageToken())
	if err != nil {
		return nil, fieldError("page_token", publicInvalidPageToken, "")
	}
	pageSize := req.GetPageSize()
	if pageSize == 0 {
		pageSize = defaultEventPage
	}
	if req.GetFollowCursor() != "" {
		return s.newEvents(ctx, req, query, pageSize)
	}
	followCursor := ""
	// Read before the page: an event saved between the two reads is in both, never in neither.
	if req.GetIncludeFollowCursor() {
		cursor, startErr := follow.Start(ctx, s.db, query.Follow())
		if startErr != nil {
			return nil, fmt.Errorf("start following events: %w", startErr)
		}
		followCursor = cursor.Encode()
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
		return nil, fmt.Errorf("count events: %w", err)
	}
	query.BeforeSeq = int64(before)
	query.Limit = pageSize + 1
	rows, err := s.listEvents(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}
	response := &eventv1.ListEventsResponse{
		Events:       rows,
		TotalCount:   total,
		StreamCursor: eventPosition(position).encode(),
		FollowCursor: followCursor,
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

// newEvents lists the events query selects among those saved since req's follow_cursor.
func (s *eventReader) newEvents(
	ctx context.Context,
	req eventReadRequest,
	query events.Query,
	pageSize int32,
) (*eventv1.ListEventsResponse, error) {
	if req.GetIncludeFacets() {
		return nil, fieldError("include_facets", "set include_facets or follow_cursor, not both", "")
	}
	next, err := checkNew(ctx, s.db, req, query.Follow(), pageSize)
	if err != nil {
		return nil, err
	}
	response := &eventv1.ListEventsResponse{FollowCursor: next.Cursor.Encode(), Reload: next.Reload, More: next.More}
	if len(next.Seqs) == 0 {
		return response, nil
	}
	query.Seqs, query.Limit = next.Seqs[:min(len(next.Seqs), int(pageSize))], pageSize
	// A cached plan reads the scope's history for a handful of seqs.
	db := plannedPerCall{s.db}
	rows, err := events.List(ctx, db, query)
	if err != nil {
		return nil, fmt.Errorf("list new events: %w", err)
	}
	if response.Events, err = entriesProto(rows); err != nil {
		return nil, err
	}
	response.TotalCount, err = totalCount(ctx, req.GetIncludeTotalCount(),
		func(ctx context.Context, limit int32) (int64, error) {
			query.Seqs, query.Limit = next.Seqs, limit
			return events.Count(ctx, db, query)
		})
	if err != nil {
		return nil, fmt.Errorf("count new events: %w", err)
	}
	return response, nil
}

func (s *eventReader) facets(ctx context.Context, query events.Query) ([]*eventv1.EventFacet, error) {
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
	ids, err := s.queries.ListWorkspaceResourceIDs(ctx, genDb.ListWorkspaceResourceIDsParams{
		WorkspaceID: workspaceID, Ids: granted,
	})
	if err != nil {
		return nil, fmt.Errorf("list the granted resources of workspace %s: %w", workspaceID, err)
	}
	var readable []uuid.UUID
	for _, id := range ids {
		if authorize(ctx, s.authz, actions.ListResourceAuditEvents, id) == nil ||
			authorize(ctx, s.authz, actions.ListResourceAuditAdminEvents, id) == nil {
			readable = append(readable, id)
		}
	}
	return readable, nil
}

func (s *EventServer) authorizeListScope(
	ctx context.Context,
	req *eventv1.ListEventsRequest,
) (eventScope, error) {
	orgID, err := parseID("org_id", req.GetOrgId())
	if err != nil {
		return eventScope{}, err
	}
	if orgID == uuid.Nil {
		return eventScope{}, fieldError("org_id", "organization ID must not be nil", "")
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
		denied := authorize(ctx, s.authz, actions.ListWorkspaceAuditEvents, workspaceID)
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
		if systemErr := authorizeSystem(ctx, s.authz, actions.ListInstallationEvents); systemErr != nil {
			return eventScope{}, err
		}
	}
	return eventScope{kind: eventScopeOrg, orgID: orgID}, nil
}

func (s *eventReader) listEvents(ctx context.Context, query events.Query) ([]*eventv1.Event, error) {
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
		out[i].OrgName, out[i].ResourceName, out[i].ResourceSlug = row.OrgName, row.ResourceName, row.ResourceSlug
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
		EnvironmentId: req.GetEnvironmentId(),
		StartTime:     req.GetStartTime(), EndTime: req.GetEndTime(), Filter: req.GetFilter(),
		Types: req.GetTypes(), ReadableResources: req.GetReadableResources(), ResourceIds: req.GetResourceIds(),
		DeploymentId: req.GetDeploymentId(),
	}
	if err = validateEventRange(scoped); err != nil {
		return err
	}
	scope, err := s.authorizeListScope(ctx, scoped)
	if err != nil {
		return err
	}
	query, err := eventQuery(scoped, scope.query())
	if err != nil {
		return err
	}
	return s.streamEvents(ctx, query, req.GetCursor(), eventStream{
		sendHeaders: stream.SendHeaders,
		send: func(entries []*eventv1.Event, cursor string) error {
			return stream.Send(&eventv1.StreamEventsResponse{Events: entries, Cursor: cursor})
		},
	}, func(check context.Context) error {
		current, checkErr := s.authorizeListScope(check, scoped)
		if checkErr != nil {
			return checkErr
		}
		if eventScopeNarrowed(scope, current) {
			return connect.NewError(connect.CodeAborted, "event subscription access changed")
		}
		return nil
	})
}

type eventStream struct {
	sendHeaders func() error
	send        func([]*eventv1.Event, string) error
}

func (s *eventReader) streamEvents(
	ctx context.Context, query events.Query, cursor string, stream eventStream,
	recheck func(context.Context) error,
) (err error) {
	ctx, stop, err := auth.GuardStream(ctx, recheck)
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
	// The stream sends only when events arrive; open it for the client before the first one.
	if err = stream.sendHeaders(); err != nil {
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
			if err = ctx.Err(); err != nil {
				return err
			}
			if sendErr := stream.send(streamed, position.encode()); sendErr != nil {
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

func validateEventRange(req eventReadRequest) error {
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

func (scope eventScope) query() events.Query {
	query := events.Query{OrgID: scope.orgID, ResourceIDs: scope.resourceIDs, ResourcesOnly: scope.resourcesOnly}
	if scope.kind != eventScopeOrg {
		query.WorkspaceID = &scope.workspaceID
	}
	if scope.kind == eventScopeResource {
		query.ResourceID = &scope.resourceID
	}
	return query
}

func eventQuery(req eventReadRequest, query events.Query) (events.Query, error) {
	query.Types, query.Filter = req.GetTypes(), eventFilter(req.GetFilter())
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
		Producers: f.GetProducers(), Resources: f.GetResources(), RequestID: f.GetRequestId(),
	}
}

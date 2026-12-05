package events

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	genDb "github.com/team-loco/loco/api/gen/db"
)

// Query selects events within optional scope and time bounds: an organization's, or with no
// OrgID every event, or with InstallationOnly the ones that belong to no organization.
type Query struct {
	OrgID            uuid.UUID
	ClusterID        *uuid.UUID
	InstallationOnly bool
	WorkspaceID      *uuid.UUID
	ResourceID       *uuid.UUID
	// ResourceIDs, when set, keeps events of these resources.
	ResourceIDs []uuid.UUID
	// ResourcesOnly keeps events of resources currently in the event's workspace.
	ResourcesOnly bool
	EnvironmentID *uuid.UUID
	// DeploymentID keeps the events of a deployment and the build it deploys.
	DeploymentID *uuid.UUID
	Start, End   *time.Time
	// BeforeSeq, when positive, selects events with a lower seq.
	BeforeSeq     int64
	AfterPosition *int64
	Stream        bool
	// Types, when set, keeps events of these types.
	Types  []string
	Filter Filter
	Limit  int32
}

// Filter keeps the events whose value for each key set is one of that key's values; an unset key keeps
// every event. Resources are resource names.
type Filter struct {
	Types, Severities, Regions, Reasons, Producers, Resources []string
	// RequestID keeps the events of one request; empty keeps every event.
	RequestID string
	Query     string
}

// Entry is a stored event with the dashboard's labels for it.
type Entry struct {
	genDb.Event
	// Title, Severity and Region are the dashboard's labels for the event, from event_title,
	// event_severity and event_region.
	Title    string
	Severity string
	Region   string
	// OrgName is the organization's name; empty when it is deleted or the event belongs to none.
	OrgName string
	// Initiator is the audit_principals principal that requested the build or deployment the
	// event is about; nil for other events and for pruned builds and deployments.
	Initiator []byte
}

// List reads the events q selects, newest first, or in stream order for a stream.
func List(ctx context.Context, db genDb.DBTX, q Query) ([]Entry, error) {
	source, args := q.selectSQL(q.Stream)
	name, order := "ListEvents", "e.seq DESC"
	if q.Stream {
		name, order = "StreamEvents", "e.stream_position"
	}
	rows, err := db.Query(
		ctx,
		"-- name: "+name+" :many\n"+`SELECT e.*, event_title(e.type, e.data), event_severity(e.type, e.data),
        event_region(e.data), COALESCE(o.name, '')::text, ip.principal
    FROM (`+source+`) e
    LEFT JOIN organizations o ON o.id = e.org_id
    LEFT JOIN builds sb ON e.subject_type = 'build' AND sb.id = e.subject_id
    LEFT JOIN deployment_requests sd ON e.subject_type = 'deployment' AND sd.id = e.subject_id
    LEFT JOIN audit_principals ip ON ip.id = COALESCE(sb.requested_by_audit_id, sd.requested_by_audit_id)
    ORDER BY `+order,
		args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Entry])
}

// Count counts the events q selects, at most q.Limit of them.
func Count(ctx context.Context, db genDb.DBTX, q Query) (int64, error) {
	publicationOrder := (q.Stream || q.AfterPosition != nil) && q.BeforeSeq <= 0
	source, args := q.selectSQL(publicationOrder)
	var count int64
	err := db.QueryRow(ctx, "-- name: CountEvents :one\nSELECT count(*) FROM ("+source+") capped", args...).
		Scan(&count)
	return count, err
}

// Facet is the events per value of one key.
type Facet struct {
	Key, Value string
	Count      int64
}

// Facets counts each facet key's values over the newest q.Limit events q selects, applying text search
// but ignoring the other q.Filter fields.
func Facets(ctx context.Context, db genDb.DBTX, q Query) ([]Facet, error) {
	q.Filter = Filter{Query: q.Filter.Query}
	source, args := q.selectSQL(false)
	rows, err := db.Query(ctx, `-- name: CountEventFacets :many
SELECT f.key, f.value, count(*)
    FROM (`+source+`) e
    LEFT JOIN resources r ON r.id = e.resource_id
    CROSS JOIN LATERAL (VALUES
        ('type'::text, e.type), ('severity', event_severity(e.type, e.data)), ('region', event_region(e.data)),
        ('reason', e.reason), ('producer', e.producer_type::text), ('resource', COALESCE(r.name, ''))
    ) f(key, value)
    WHERE f.value <> ''
    GROUP BY f.key, f.value
    ORDER BY f.key, count(*) DESC, f.value`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Facet])
}

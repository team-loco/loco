package events

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	apiDb "github.com/team-loco/loco/api/db"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/filtersql"
	"github.com/team-loco/loco/internal/logquery"
)

// Query selects events within optional scope and time bounds: an organization's, or with no
// OrgID every event, or with InstallationOnly the ones that belong to no organization.
type Query struct {
	OrgID            uuid.UUID
	InstallationOnly bool
	WorkspaceID      *uuid.UUID
	ResourceID       *uuid.UUID
	// ResourceIDs, when set, keeps events of these resources.
	ResourceIDs []uuid.UUID
	// ResourcesOnly keeps events of resources currently in the event's workspace.
	ResourcesOnly bool
	EnvironmentID *uuid.UUID
	DeploymentID  *uuid.UUID
	Start, End    *time.Time
	// BeforeSeq, when positive, selects events with a lower seq.
	BeforeSeq     int64
	AfterPosition *int64
	Stream        bool
	// Types, when set, keeps events of these types.
	Types  []string
	Filter logquery.Expr
	Limit  int32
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

const listSelect = `SELECT e.seq, e.stream_position, e.id, e.type, e.org_id, e.workspace_id, e.resource_id,
	e.environment_id, e.deployment_id, e.producer_type, e.producer_id, e.subject_type, e.subject_id, e.reason,
	e.message, e.request_id, e.traceparent, e.data, e.occurred_at, e.recorded_at,
	event_title(e.type, e.data), event_severity(e.type, e.data), event_region(e.data), COALESCE(o.name, ''),
	ip.principal` + listTables + `
LEFT JOIN builds sb ON e.subject_type = '` + SubjectBuild + `' AND sb.id = e.subject_id
LEFT JOIN deployments sd ON e.subject_type = '` + SubjectDeployment + `' AND sd.id = e.subject_id
LEFT JOIN audit_principals ip ON ip.id = COALESCE(sb.requested_by_audit_id, sd.requested_by_audit_id)
WHERE true`

const listFrom = listTables + `
WHERE true`

const listTables = `
FROM events e
LEFT JOIN organizations o ON o.id = e.org_id
LEFT JOIN resources r ON r.id = e.resource_id
LEFT JOIN workspaces w ON w.id = e.workspace_id
LEFT JOIN environments n ON n.id = e.environment_id`

// List reads the events q selects, newest first, or in stream order for a stream.
func List(ctx context.Context, db genDb.DBTX, q Query) ([]Entry, error) {
	sql, args := listSQL(q)
	rows, err := db.Query(ctx, apiDb.Named("ListEvents", sql), args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Entry, error) {
		var e Entry
		err := row.Scan(
			&e.Seq, &e.StreamPosition, &e.ID, &e.Type, &e.OrgID, &e.WorkspaceID, &e.ResourceID, &e.EnvironmentID,
			&e.DeploymentID, &e.ProducerType, &e.ProducerID, &e.SubjectType, &e.SubjectID, &e.Reason, &e.Message,
			&e.RequestID, &e.Traceparent, &e.Data, &e.OccurredAt, &e.RecordedAt,
			&e.Title, &e.Severity, &e.Region, &e.OrgName, &e.Initiator,
		)
		return e, err
	})
}

func listSQL(q Query) (string, []any) {
	b := &filtersql.Binder{}
	sql := listSelect + where(q, b)
	if q.Stream {
		sql += " ORDER BY e.stream_position"
	} else {
		sql += " ORDER BY e.seq DESC"
	}
	sql += " LIMIT " + b.Bind(q.Limit)
	return sql, b.Args
}

// Count counts the events q selects, at most q.Limit of them.
func Count(ctx context.Context, db genDb.DBTX, q Query) (int64, error) {
	b := &filtersql.Binder{}
	sql := "SELECT count(*) FROM (SELECT 1" + listFrom + where(q, b) + " LIMIT " + b.Bind(q.Limit) + ") capped"
	var n int64
	err := db.QueryRow(ctx, apiDb.Named("CountEvents", sql), b.Args...).Scan(&n)
	return n, err
}

// where is the conditions after listFrom's WHERE.
func where(q Query, b *filtersql.Binder) string {
	sql := ""
	if q.OrgID != uuid.Nil {
		sql += " AND e.org_id = " + b.Bind(q.OrgID)
	} else if q.InstallationOnly {
		sql += " AND e.org_id IS NULL"
	}
	if len(q.Types) > 0 {
		sql += " AND e.type = ANY(" + b.Bind(q.Types) + ")"
	}
	if q.WorkspaceID != nil {
		sql += " AND e.workspace_id = " + b.Bind(*q.WorkspaceID)
	}
	if q.ResourceID != nil {
		sql += " AND e.resource_id = " + b.Bind(*q.ResourceID)
	}
	if q.ResourceIDs != nil {
		sql += " AND e.resource_id = ANY(" + b.Bind(q.ResourceIDs) + ")"
	}
	if q.ResourcesOnly {
		sql += " AND r.workspace_id = e.workspace_id"
	}
	if q.EnvironmentID != nil {
		sql += " AND e.environment_id = " + b.Bind(*q.EnvironmentID)
	}
	if q.DeploymentID != nil {
		sql += " AND " + deploymentEventsSQL(b.Bind(*q.DeploymentID))
	}
	if q.Start != nil {
		sql += " AND e.occurred_at >= " + b.Bind(*q.Start)
	}
	if q.End != nil {
		sql += " AND e.occurred_at < " + b.Bind(*q.End)
	}
	if q.BeforeSeq > 0 {
		sql += " AND e.seq < " + b.Bind(q.BeforeSeq)
	}
	if q.Stream || q.AfterPosition != nil {
		var position int64
		if q.AfterPosition != nil {
			position = *q.AfterPosition
		}
		sql += " AND e.stream_position > " + b.Bind(position)
	}
	if q.Filter != nil {
		sql += " AND " + querySQL(q.Filter, b)
	}
	return sql
}

// deploymentEventsSQL keeps the events of the deployment the placeholder names: those that carry its ID and
// those of the build it deploys, which carry the build as their subject.
func deploymentEventsSQL(deployment string) string {
	return "(e.deployment_id = " + deployment + " OR (e.subject_type = '" + SubjectBuild + "' AND e.subject_id = " +
		"(SELECT NULLIF(d.spec->'build'->>'buildId', '')::uuid FROM deployments d WHERE d.id = " + deployment + ")))"
}

// Facet is the events per value of one key.
type Facet struct {
	Key, Value string
	Count      int64
}

// facetValues are the facet keys over the subquery e of Facets.
const facetValues = `(VALUES ('type', e.type), ('severity', event_severity(e.type, e.data)),
	('region', event_region(e.data)), ('reason', e.reason), ('producer', e.producer_type::text),
	('resource', COALESCE(e.resource_name, '')))`

// Facets counts each facet key's values over the newest q.Limit events q selects, ignoring q.Filter.
func Facets(ctx context.Context, db genDb.DBTX, q Query) ([]Facet, error) {
	q.Filter = nil
	b := &filtersql.Binder{}
	sql := "SELECT f.key, f.value, count(*) FROM (SELECT e.type, e.data, e.reason, e.producer_type, " +
		"r.name AS resource_name" + listFrom + where(q, b) +
		" ORDER BY e.seq DESC LIMIT " + b.Bind(q.Limit) + ") e" +
		" CROSS JOIN LATERAL " + facetValues + " f(key, value) WHERE f.value <> '' GROUP BY f.key, f.value" +
		" ORDER BY f.key, count(*) DESC, f.value"
	rows, err := db.Query(ctx, apiDb.Named("CountEventFacets", sql), b.Args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Facet, error) {
		var f Facet
		err := row.Scan(&f.Key, &f.Value, &f.Count)
		return f, err
	})
}

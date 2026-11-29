package audit

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	apiDb "github.com/team-loco/loco/api/db"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/filtersql"
	"github.com/team-loco/loco/internal/logquery"
)

// Query selects audit records within optional scope and time bounds: an organization's, or with
// no OrgID every record, or with InstallationOnly the ones that belong to no organization.
type Query struct {
	OrgID            uuid.UUID
	InstallationOnly bool
	WorkspaceID      *uuid.UUID
	ResourceID       *uuid.UUID
	EnvironmentID    *uuid.UUID
	Start, End       *time.Time
	// BeforeSeq, when positive, selects records with a lower seq.
	BeforeSeq     int64
	AfterPosition *int64
	Stream        bool
	// Actions, when set, keeps records of these actions.
	Actions []string
	Filter  logquery.Expr
	Limit   int32
}

// Entry is a stored audit record and the name of its organization.
type Entry struct {
	genDb.AuditLog
	// OrgName is the organization's name, or the name a record about a deleted organization holds.
	OrgName string
}

// Fields an audit query names.
const (
	actorField     = "actor"
	actorTypeField = "actor_type"
	targetField    = "target"
	typeField      = "type"
	requestField   = "request"
	resourceField  = "resource"
	outcomeField   = "outcome"
)

var queryFields = map[string]bool{
	actorField: true, actorTypeField: true, targetField: true, typeField: true, requestField: true,
	resourceField: true, outcomeField: true,
}

// The query reads records a and the resource r, workspace w and environment n they name, for
// their current names; identity comes only from the record's snapshot.
const (
	actorValues  = "(SELECT unnest(ARRAY[a.principal_name, a.principal_email]))"
	targetValues = "(SELECT unnest(ARRAY[a.target_id::text, a.target_name, a.data->>'name', a.data->>'domain', " +
		"r.slug, r.name, w.name, n.slug, n.name]) " +
		"UNION ALL SELECT jsonb_array_elements_text(" +
		"CASE WHEN jsonb_typeof(a.data->'names') = 'array' THEN a.data->'names' END))"
	textColumns = "(SELECT unnest(ARRAY[a.action, a.principal_name, a.principal_email, a.outcome_reason, " +
		"a.data->>'reason', a.data->>'message', a.data->>'deploymentId', a.data->>'buildId']))"
)

const listColumns = `SELECT a.seq, a.stream_position, a.id, a.action, a.outcome, a.outcome_reason, a.repeat_count,
	a.org_id, a.workspace_id, a.resource_id, a.environment_id, a.target_type, a.target_id, a.target_name,
	a.principal_type, a.principal_id, a.principal_name, a.principal_email, a.credential_type, a.credential_id,
	a.credential_name, a.token_owner_type, a.token_owner_id, a.acted_as_operator, a.client_ip, a.user_agent,
	a.request_id, a.traceparent, a.changes, a.data, a.occurred_at,
	COALESCE(o.name, CASE WHEN a.target_type = 'organization' THEN a.data->>'name' END, '')`

const fromRecords = `
FROM audit_log a
LEFT JOIN organizations o ON o.id = a.org_id
LEFT JOIN resources r ON r.id = a.resource_id
LEFT JOIN workspaces w ON w.id = a.workspace_id
LEFT JOIN environments n ON n.id = a.environment_id
WHERE true`

// ValidateQuery rejects fields an audit query does not have and number comparisons.
func ValidateQuery(expr logquery.Expr) error {
	return filtersql.ValidateFields(expr, queryFields)
}

// searchStatementTimeout bounds a read with text, which scans every record in scope when few match.
const searchStatementTimeout = 60 * time.Second

// List reads the records q selects, newest first, or in stream order for a stream.
func List(ctx context.Context, pool *pgxpool.Pool, q Query) ([]Entry, error) {
	var entries []Entry
	err := read(ctx, pool, q, func(db genDb.DBTX) error {
		var err error
		entries, err = list(ctx, db, q)
		return err
	})
	return entries, err
}

// Count counts the records q selects, at most q.Limit of them.
func Count(ctx context.Context, pool *pgxpool.Pool, q Query) (int64, error) {
	b := &filtersql.Binder{}
	sql := "SELECT count(*) FROM (SELECT 1" + fromRecords + where(q, b) + " LIMIT " + b.Bind(q.Limit) + ") capped"
	var n int64
	err := read(ctx, pool, q, func(db genDb.DBTX) error {
		return db.QueryRow(ctx, apiDb.Named("CountAuditRecords", sql), b.Args...).Scan(&n)
	})
	return n, err
}

// read runs query on pool, or with text in q.Filter in a read-only transaction under searchStatementTimeout.
func read(ctx context.Context, pool *pgxpool.Pool, q Query, query func(genDb.DBTX) error) error {
	if !hasText(q.Filter) {
		return query(pool)
	}
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		milliseconds := strconv.FormatInt(searchStatementTimeout.Milliseconds(), 10)
		if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = "+milliseconds); err != nil {
			return err
		}
		return query(tx)
	})
}

// hasText reports whether expr has a free-text term.
func hasText(expr logquery.Expr) bool {
	switch expr := expr.(type) {
	case logquery.And:
		return slices.ContainsFunc(expr.Terms, hasText)
	case logquery.Or:
		return slices.ContainsFunc(expr.Terms, hasText)
	case logquery.Not:
		return hasText(expr.Term)
	case logquery.Text:
		return true
	}
	return false
}

func list(ctx context.Context, db genDb.DBTX, q Query) ([]Entry, error) {
	b := &filtersql.Binder{}
	sql := listColumns + fromRecords + where(q, b)
	if q.Stream {
		sql += " ORDER BY a.stream_position"
	} else {
		sql += " ORDER BY a.seq DESC"
	}
	sql += " LIMIT " + b.Bind(q.Limit)
	rows, err := db.Query(ctx, apiDb.Named("ListAuditRecords", sql), b.Args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Entry, error) {
		var e Entry
		err := row.Scan(
			&e.Seq, &e.StreamPosition, &e.ID, &e.Action, &e.Outcome, &e.OutcomeReason, &e.RepeatCount,
			&e.OrgID, &e.WorkspaceID, &e.ResourceID, &e.EnvironmentID, &e.TargetType, &e.TargetID, &e.TargetName,
			&e.PrincipalType, &e.PrincipalID, &e.PrincipalName, &e.PrincipalEmail, &e.CredentialType,
			&e.CredentialID, &e.CredentialName, &e.TokenOwnerType, &e.TokenOwnerID, &e.ActedAsOperator,
			&e.ClientIp, &e.UserAgent, &e.RequestID, &e.Traceparent, &e.Changes, &e.Data, &e.OccurredAt,
			&e.OrgName,
		)
		return e, err
	})
}

// Facet is the records per value of one key.
type Facet struct {
	Key, Value string
	Count      int64
}

// facetValues are the facet keys over the subquery a of Facets.
const facetValues = `(VALUES ('type', a.action), ('outcome', a.outcome::text),
	('actor', CASE WHEN a.principal_type = 'system' THEN 'system' ELSE a.principal_name END),
	('resource', COALESCE(a.resource_name, '')))`

// Facets counts each facet key's values over the newest q.Limit records q selects, ignoring q.Filter.
func Facets(ctx context.Context, db genDb.DBTX, q Query) ([]Facet, error) {
	q.Filter = nil
	b := &filtersql.Binder{}
	sql := "SELECT f.key, f.value, count(*) FROM (SELECT a.action, a.outcome, a.principal_type, a.principal_name, " +
		"r.name AS resource_name" + fromRecords + where(q, b) +
		" ORDER BY a.seq DESC LIMIT " + b.Bind(q.Limit) + ") a" +
		" CROSS JOIN LATERAL " + facetValues + " f(key, value) WHERE f.value <> '' GROUP BY f.key, f.value" +
		" ORDER BY f.key, count(*) DESC, f.value"
	rows, err := db.Query(ctx, apiDb.Named("CountAuditFacets", sql), b.Args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Facet, error) {
		var f Facet
		err := row.Scan(&f.Key, &f.Value, &f.Count)
		return f, err
	})
}

// where is the conditions after fromRecords' WHERE.
func where(q Query, b *filtersql.Binder) string {
	sql := ""
	if q.OrgID != uuid.Nil {
		sql += " AND a.org_id = " + b.Bind(q.OrgID)
	} else if q.InstallationOnly {
		sql += " AND a.org_id IS NULL"
	}
	if len(q.Actions) > 0 {
		sql += " AND a.action = ANY(" + b.Bind(q.Actions) + ")"
	}
	if q.WorkspaceID != nil {
		sql += " AND a.workspace_id = " + b.Bind(*q.WorkspaceID)
	}
	if q.ResourceID != nil {
		sql += " AND a.resource_id = " + b.Bind(*q.ResourceID)
	}
	if q.EnvironmentID != nil {
		sql += " AND a.environment_id = " + b.Bind(*q.EnvironmentID)
	}
	if q.Start != nil {
		sql += " AND a.occurred_at >= " + b.Bind(*q.Start)
	}
	if q.End != nil {
		sql += " AND a.occurred_at < " + b.Bind(*q.End)
	}
	if q.BeforeSeq > 0 {
		sql += " AND a.seq < " + b.Bind(q.BeforeSeq)
	}
	if q.Stream || q.AfterPosition != nil {
		var position int64
		if q.AfterPosition != nil {
			position = *q.AfterPosition
		}
		sql += " AND a.stream_position > " + b.Bind(position)
	}
	if q.Filter != nil {
		sql += " AND " + filtersql.Compile(q.Filter, b, termSQL)
	}
	return sql
}

func termSQL(expr logquery.Expr, b *filtersql.Binder) string {
	switch expr := expr.(type) {
	case logquery.Text:
		return "(" + filtersql.Contains(textColumns, expr.Value, b) + " OR " +
			filtersql.Contains(targetValues, expr.Value, b) + " OR a.request_id = " + b.Bind(expr.Value) + ")"
	case logquery.Field:
		return fieldSQL(expr, b)
	}
	panic("unknown audit query expression")
}

func fieldSQL(field logquery.Field, b *filtersql.Binder) string {
	id, idErr := uuid.Parse(field.Value)
	isID := idErr == nil && field.Match == logquery.Equal
	switch field.Key {
	case actorField:
		if isID {
			return "a.principal_id = " + b.Bind(id)
		}
		return filtersql.AnyMatches(actorValues, field, b)
	case targetField:
		if isID {
			return "a.target_id = " + b.Bind(id)
		}
		return filtersql.AnyMatches(targetValues, field, b)
	case actorTypeField:
		return filtersql.ExactMatch("a.principal_type::text", field, b)
	case typeField:
		return filtersql.ExactMatch("a.action", field, b)
	case requestField:
		return filtersql.ExactMatch("a.request_id", field, b)
	case outcomeField:
		return filtersql.ExactMatch("a.outcome::text", field, b)
	case resourceField:
		if isID {
			return "a.resource_id = " + b.Bind(id)
		}
		return filtersql.AnyMatches("(SELECT unnest(ARRAY[r.name, r.slug]))", field, b)
	}
	panic("unknown audit query field " + field.Key)
}

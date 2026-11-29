package events

import (
	"github.com/google/uuid"

	"github.com/team-loco/loco/api/pkg/filtersql"
	"github.com/team-loco/loco/internal/logquery"
)

// Fields an audit query names.
const (
	actorField     = "actor"
	actorTypeField = "actor_type"
	targetField    = "target"
	typeField      = "type"
	requestField   = "request"
	severityField  = "severity"
	regionField    = "region"
	reasonField    = "reason"
	resourceField  = "resource"
)

var queryFields = map[string]bool{
	actorField: true, actorTypeField: true, targetField: true, typeField: true, requestField: true,
	severityField: true, regionField: true, reasonField: true, resourceField: true,
}

// The audit query reads events e, the acting user u, the user an event is about, s, and the resource r,
// workspace w and environment n the event happened in.
const (
	actorValues  = "(SELECT unnest(ARRAY[u.name, u.email, e.actor_token_name]))"
	targetValues = "(SELECT unnest(ARRAY[e.subject_id::text, e.data->>'name', e.data->>'domain', s.name, s.email, " +
		"r.slug, r.name, w.name, n.slug, n.name]) " +
		"UNION ALL SELECT jsonb_array_elements_text(" +
		"CASE WHEN jsonb_typeof(e.data->'names') = 'array' THEN e.data->'names' END))"
	textColumns = "(SELECT unnest(ARRAY[e.type, u.name, u.email, e.actor_token_name, event_title(e.type, e.data), " +
		"event_region(e.data), e.data->>'reason', e.data->>'message', e.data->>'deploymentId', " +
		"e.data->>'buildId']))"
)

// ValidateQuery rejects fields an audit query does not have and number comparisons, which no audit
// field holds.
func ValidateQuery(expr logquery.Expr) error {
	return filtersql.ValidateFields(expr, queryFields)
}

// querySQL compiles a validated query into a WHERE condition, binding every value through b.
func querySQL(expr logquery.Expr, b *filtersql.Binder) string {
	return filtersql.Compile(expr, b, termSQL)
}

func termSQL(expr logquery.Expr, b *filtersql.Binder) string {
	switch expr := expr.(type) {
	case logquery.Text:
		return "(" + filtersql.Contains(textColumns, expr.Value, b) + " OR " +
			filtersql.Contains(targetValues, expr.Value, b) + " OR e.request_id = " + b.Bind(expr.Value) + ")"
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
			return "e.actor_id = " + b.Bind(id)
		}
		return filtersql.AnyMatches(actorValues, field, b)
	case targetField:
		if isID {
			return "e.subject_id = " + b.Bind(id)
		}
		return filtersql.AnyMatches(targetValues, field, b)
	case actorTypeField:
		return filtersql.ExactMatch("e.actor_type", field, b)
	case typeField:
		return filtersql.ExactMatch("e.type", field, b)
	case requestField:
		return filtersql.ExactMatch("e.request_id", field, b)
	case severityField:
		return filtersql.AnyMatches("(SELECT event_severity(e.type))", field, b)
	case regionField:
		return filtersql.AnyMatches("(SELECT event_region(e.data))", field, b)
	case reasonField:
		return filtersql.AnyMatches("(SELECT e.data->>'reason')", field, b)
	case resourceField:
		return filtersql.AnyMatches("(SELECT unnest(ARRAY[r.name, r.slug]))", field, b)
	}
	panic("unknown audit query field " + field.Key)
}

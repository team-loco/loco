package events

import (
	"github.com/google/uuid"

	"github.com/team-loco/loco/api/pkg/filtersql"
	"github.com/team-loco/loco/internal/logquery"
)

// Fields an event query names.
const (
	producerField = "producer"
	targetField   = "target"
	typeField     = "type"
	requestField  = "request"
	severityField = "severity"
	regionField   = "region"
	reasonField   = "reason"
	resourceField = "resource"
)

var queryFields = map[string]bool{
	producerField: true, targetField: true, typeField: true, requestField: true,
	severityField: true, regionField: true, reasonField: true, resourceField: true,
}

// The query reads events e and the resource r, workspace w and environment n the event happened in.
const (
	targetValues = "(SELECT unnest(ARRAY[e.subject_id::text, e.data->>'name', e.data->>'domain', " +
		"r.slug, r.name, w.name, n.slug, n.name]) " +
		"UNION ALL SELECT jsonb_array_elements_text(" +
		"CASE WHEN jsonb_typeof(e.data->'names') = 'array' THEN e.data->'names' END))"
	textColumns = "(SELECT unnest(ARRAY[e.type, e.producer_type::text, event_title(e.type, e.data), " +
		"event_region(e.data), e.reason, e.message, e.data->>'deploymentId', e.data->>'buildId']))"
)

// ValidateQuery rejects fields an event query does not have and number comparisons, which no event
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
	panic("unknown event query expression")
}

func fieldSQL(field logquery.Field, b *filtersql.Binder) string {
	id, idErr := uuid.Parse(field.Value)
	isID := idErr == nil && field.Match == logquery.Equal
	switch field.Key {
	case producerField:
		if isID {
			return "e.producer_id = " + b.Bind(id)
		}
		return filtersql.ExactMatch("e.producer_type::text", field, b)
	case targetField:
		if isID {
			return "e.subject_id = " + b.Bind(id)
		}
		return filtersql.AnyMatches(targetValues, field, b)
	case typeField:
		return filtersql.ExactMatch("e.type", field, b)
	case requestField:
		return filtersql.ExactMatch("e.request_id", field, b)
	case severityField:
		return filtersql.AnyMatches("(SELECT event_severity(e.type, e.data))", field, b)
	case regionField:
		return filtersql.AnyMatches("(SELECT event_region(e.data))", field, b)
	case reasonField:
		return filtersql.AnyMatches("(SELECT e.reason)", field, b)
	case resourceField:
		return filtersql.AnyMatches("(SELECT unnest(ARRAY[r.name, r.slug]))", field, b)
	}
	panic("unknown event query field " + field.Key)
}

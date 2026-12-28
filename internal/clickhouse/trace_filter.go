package clickhouse

import (
	"strings"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/internal/logquery"
)

// Fields a trace query names directly besides TraceField and ResourceField; every other key is a
// span attribute, falling back to a resource attribute. Cases: testdata/query-keys.json.
const (
	StatusField    = "status"
	DurationField  = "duration"
	SpanNameField  = "span"
	SpanCountField = "spans"
)

// traceFields are the fields a trace query names directly.
var traceFields = map[string]bool{
	TraceField: true, ResourceField: true, StatusField: true, DurationField: true, SpanNameField: true,
	SpanCountField: true,
}

// traceStatuses maps the status values, ok and error, to their trace statuses.
var traceStatuses = func() map[string]observabilityv1.TraceStatus {
	statuses := make(map[string]observabilityv1.TraceStatus)
	for _, status := range []observabilityv1.TraceStatus{
		observabilityv1.TraceStatus_TRACE_STATUS_OK, observabilityv1.TraceStatus_TRACE_STATUS_ERROR,
	} {
		statuses[strings.ToLower(strings.TrimPrefix(status.String(), "TRACE_STATUS_"))] = status
	}
	return statuses
}()

var spanAttributes = attributeMap{column: "SpanAttributes", items: "SpanAttributeItems"}

// TraceFilter is a parsed trace query; Resources are the names its resource fields match.
type TraceFilter struct {
	Query     logquery.Expr
	Resources []ResourceName
}

// ValidateTraceFilter rejects fields a trace query cannot use: an @path, since spans have no
// message, the loco. attributes Loco sets, a status other than ok or error, a duration or span count
// without a number comparison, and number comparisons on trace, resource and span name.
func ValidateTraceFilter(expr logquery.Expr) error {
	return logquery.CheckFields(expr, func(field logquery.Field) error {
		if field.Path != nil {
			return fieldError(field, "spans have no message; write span attributes as key:value")
		}
		if err := rejectReserved(field, "filter by resource"); err != nil {
			return err
		}
		if !traceFields[field.Key] {
			return nil
		}
		switch field.Key {
		case StatusField:
			if _, ok := traceStatuses[strings.ToLower(field.Value)]; !ok || field.Match != logquery.Equal {
				return fieldError(field, "status is ok or error")
			}
		case DurationField:
			if field.Match == logquery.Equal || field.Match == logquery.Prefix {
				return fieldError(field, "duration compares milliseconds, as in >100 or 100..500")
			}
		case SpanCountField:
			if field.Match == logquery.Equal || field.Match == logquery.Prefix {
				return fieldError(field, "spans compares a span count, as in >5 or 2..10")
			}
		case TraceField, ResourceField, SpanNameField:
			return rejectNumbers(field)
		}
		return nil
	})
}

// traceFilterSQL compiles a parsed trace query into a HAVING condition on the traces
// buildTraceSummaryQuery groups, binding every value through b. A span name field counts the
// trace's matching spans as it groups them. A resource or attribute field
// matches a trace when any of its spans that spans selects matches it, through a subquery the
// table's indexes can skip granules for.
func traceFilterSQL(expr logquery.Expr, resources []ResourceName, spans func() string, b binder) string {
	return filterSQL(expr, func(text logquery.Text) string {
		return "positionCaseInsensitiveUTF8(root.1, " + b.str(text.Value) + ") > 0"
	}, func(field logquery.Field) string {
		return traceFieldSQL(field, resources, spans, b)
	})
}

func traceFieldSQL(field logquery.Field, resources []ResourceName, spans func() string, b binder) string {
	switch field.Key {
	case StatusField:
		return "status = " + b.num(int64(traceStatuses[strings.ToLower(field.Value)]))
	case DurationField:
		return numberSQL("duration_nanos / 1e6", field, b)
	case SpanCountField:
		return numberSQL("span_count", field, b)
	case SpanNameField:
		field.Value = strings.ToLower(field.Value)
		return "countIf(" + stringMatch("lowerUTF8(SpanName)", field, b) + ") > 0"
	case TraceField:
		field.Value = strings.ToLower(field.Value)
		return stringMatch("TraceId", field, b)
	}
	// spans binds its values before the match does, in the order they appear.
	where := spans()
	var match string
	if field.Key == ResourceField {
		match = resourceSQL(resourceColumn, field, resources, b)
	} else if sql, ok := resourceAttributeSQL(field, b); ok {
		match = sql
	} else {
		match = attributeSQL(field, spanAttributes, b)
	}
	return "TraceId IN (SELECT TraceId FROM otel_traces WHERE " + where + " AND " + match + ")"
}

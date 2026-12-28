package clickhouse

import (
	"strings"

	"github.com/team-loco/loco/internal/logquery"
)

// MetricsFilter is a parsed metrics query; Resources are the names its resource fields match.
type MetricsFilter struct {
	Query     logquery.Expr
	Resources []ResourceName
}

// pointAttributes are a data point's own attributes.
var pointAttributes = attributeMap{column: "Attributes"}

// ValidateMetricsFilter rejects terms a metrics query cannot use: text and @path, since metrics have
// no message, the loco. attributes Loco sets, number comparisons on resource, region and replica, and
// the other fields a log or trace query names directly.
func ValidateMetricsFilter(expr logquery.Expr) error {
	return logquery.CheckTerms(expr, func(term logquery.Expr) error {
		if text, ok := term.(logquery.Text); ok {
			return &logquery.SyntaxError{
				Position: text.Position, Message: "metrics have no message to search; filter by key:value",
			}
		}
		field, ok := term.(logquery.Field)
		if !ok {
			return nil
		}
		if field.Path != nil {
			return fieldError(field, "metrics have no message; write attributes as key:value")
		}
		if err := rejectReserved(field, "filter by resource or region"); err != nil {
			return err
		}
		switch field.Key {
		case ResourceField, RegionField, ReplicaField:
			return rejectNumbers(field)
		}
		if logFields[field.Key] || traceFields[field.Key] {
			return fieldError(field, "%s does not apply to metrics", field.Key)
		}
		return nil
	})
}

// metricsFilterSQL compiles the request's parsed query into a WHERE condition on a metrics table,
// binding every value through b.
func metricsFilterSQL(req *MetricsQuery, b binder) string {
	return filterSQL(req.Filter.Query, noText, func(field logquery.Field) string {
		if attribute, ok := strings.CutPrefix(field.Key, resourceAttributePrefix); ok {
			return stringMatch(systemMetricColumn(req, attribute, b), field, b)
		}
		return metricFieldSQL(seriesResource(req), pointAttributes, field, req.Filter.Resources, b)
	})
}

// requestFilterSQL compiles a parsed metrics query into a WHERE condition on the gateway's access
// logs, whose log attributes stand in for a data point's.
func requestFilterSQL(filter MetricsFilter, b binder) string {
	return filterSQL(filter.Query, noText, func(field logquery.Field) string {
		return metricFieldSQL(resourceColumn, logAttributes, field, filter.Resources, b)
	})
}

func metricFieldSQL(
	resource string,
	own attributeMap,
	field logquery.Field,
	resources []ResourceName,
	b binder,
) string {
	switch field.Key {
	case ResourceField:
		return resourceSQL(resource, field, resources, b)
	case RegionField:
		return exactRegionSQL(field, b)
	case ReplicaField:
		return stringMatch("Replica", field, b)
	}
	return attributeSQL(field, own, b)
}

// exactRegionSQL matches a region written as recorded or in the lower case of region codes, with a
// comparison the metrics tables' ResourceAttributes indexes can serve.
func exactRegionSQL(field logquery.Field, b binder) string {
	match := func(value string) string {
		field.Value = value
		return stringMatch("ResourceAttributes["+b.str(regionAttribute)+"]", field, b)
	}
	typed, lower := field.Value, strings.ToLower(field.Value)
	if typed == lower {
		return match(lower)
	}
	return "(" + match(typed) + " OR " + match(lower) + ")"
}

// systemMetricColumn is the column that holds the identity SystemFields rewrote a field to.
func systemMetricColumn(req *MetricsQuery, attribute string, b binder) string {
	for name, group := range systemFields {
		if group.attribute == attribute {
			return metricAttribute(req.WorkspaceID, req.GetMetricName(), name, b)
		}
	}
	panic("unknown system field " + attribute)
}

func noText(logquery.Text) string {
	panic("metrics query with text passed validation")
}

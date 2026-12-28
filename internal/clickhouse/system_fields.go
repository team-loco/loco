package clickhouse

import (
	"strings"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"

	"github.com/team-loco/loco/internal/logquery"
	"github.com/team-loco/loco/internal/systemtenant"
)

// The resource attributes that identify the sender of Loco's own telemetry.
const (
	componentAttribute = "service.name"
	clusterAttribute   = "loco.cluster.id"
	nodeAttribute      = "k8s.node.name"
	replicaAttribute   = "loco.replica"
)

// seriesGroup is a resource attribute that splits metric series, and the metric table column holding it; on
// control-plane rows, ClusterId holds a data point's loco.cluster.id when it has one.
type seriesGroup struct {
	attribute, column string
}

const nodeFilter = "node"

var (
	componentGroup = seriesGroup{componentAttribute, "ServiceName"}
	clusterGroup   = seriesGroup{clusterAttribute, "ClusterId"}
	nodeGroup      = seriesGroup{nodeAttribute, "NodeName"}
	podGroup       = seriesGroup{replicaAttribute, "Replica"}
)

// systemFields maps the names the system scope filters by to the resource attributes of Loco's
// own telemetry, rather than log, span or data-point attributes of the same name.
var systemFields = map[string]seriesGroup{
	"component": componentGroup,
	"cluster":   clusterGroup,
	nodeFilter:  nodeGroup,
}

// metricGroups maps each installation metric group to the identities that name its series.
var metricGroups = map[observabilityv1.MetricGroup][]seriesGroup{
	observabilityv1.MetricGroup_METRIC_GROUP_CLUSTER:   {clusterGroup},
	observabilityv1.MetricGroup_METRIC_GROUP_COMPONENT: {componentGroup},
	observabilityv1.MetricGroup_METRIC_GROUP_NODE:      {clusterGroup, nodeGroup},
	observabilityv1.MetricGroup_METRIC_GROUP_POD:       {clusterGroup, podGroup},
}

// resourceAttributePrefix marks a field key that names a resource attribute only; no parsed key
// contains it.
const resourceAttributePrefix = "\x00resource:"

// SystemFields rewrites the identity fields of a system-scope query to the resource
// attributes of the sender, never a log or span attribute of the same name.
func SystemFields(expr logquery.Expr) logquery.Expr {
	switch expr := expr.(type) {
	case logquery.And:
		return logquery.And{Terms: systemTerms(expr.Terms)}
	case logquery.Or:
		return logquery.Or{Terms: systemTerms(expr.Terms)}
	case logquery.Not:
		return logquery.Not{Term: SystemFields(expr.Term)}
	case logquery.Field:
		if group, ok := systemFields[expr.Key]; ok {
			expr.Key = resourceAttributePrefix + group.attribute
		}
		return expr
	}
	return expr
}

// ValidateSystemFilter rejects number comparisons on the fields SystemFields rewrites, which hold text.
func ValidateSystemFilter(expr logquery.Expr) error {
	return logquery.CheckFields(expr, func(field logquery.Field) error {
		if _, ok := systemFields[field.Key]; ok {
			return rejectNumbers(field)
		}
		return nil
	})
}

// resourceAttributeSQL matches a field SystemFields rewrote against the resource attribute it names.
func resourceAttributeSQL(field logquery.Field, b binder) (string, bool) {
	attribute, ok := strings.CutPrefix(field.Key, resourceAttributePrefix)
	if !ok {
		return "", false
	}
	return stringMatch("ResourceAttributes["+b.str(attribute)+"]", field, b), true
}

func systemTerms(terms []logquery.Expr) []logquery.Expr {
	rewritten := make([]logquery.Expr, len(terms))
	for i, term := range terms {
		rewritten[i] = SystemFields(term)
	}
	return rewritten
}

// metricAttribute is the column expression a metrics request's attribute key filters: the data
// point's own attribute, or an identity column in the system scope.
func metricAttribute(workspaceID, metricName, key string, b binder) string {
	if workspaceID == systemtenant.WorkspaceID {
		source, ok := podMetricSources[metricName]
		if ok && key == nodeFilter {
			return "Attributes[" + b.str(source.nodeAttribute) + "]"
		}
		if group, ok := systemFields[key]; ok {
			return group.column
		}
	}
	return "Attributes[" + b.str(key) + "]"
}

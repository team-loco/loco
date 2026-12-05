package events

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// The projection follows genDb.Event's field order; List appends Entry's display fields.
const eventColumns = `e.seq, e.stream_position, e.id, e.type, e.org_id, e.workspace_id,
    e.resource_id, e.environment_id, e.deployment_id, e.producer_type, e.producer_id,
    e.subject_type, e.subject_id, e.reason, e.message, e.request_id, e.traceparent,
    e.data, e.occurred_at, e.recorded_at`

// selectSQL owns every event scope and filter. Public identity predicates select ordered keys
// before payload/value predicates. Cluster reads expose the association directly to the outer cap,
// so the planner can cost its ordered index access against the page budget. All filters precede it.
func (q Query) selectSQL(publicationOrder bool) (string, []any) {
	var args []any
	var keys, values []string
	bind := func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args))
	}
	addKey := func(column, operator string, value any) {
		keys = append(keys, column+" "+operator+" "+bind(value))
	}
	addValues := func(column string, items []string) {
		if len(items) == 1 {
			values = append(values, column+" = "+bind(items[0]))
		} else if len(items) > 1 {
			values = append(values, column+" = ANY("+bind(items)+"::text[])")
		}
	}
	relation, typeColumn := "events", "k.type"
	if q.ClusterID != nil {
		relation, typeColumn = "event_clusters", "k.event_type"
		addKey("k.cluster_id", "=", *q.ClusterID)
	}
	// Public identity predicates belong on the key source. Cluster keys carry only cluster/type
	// metadata, so the same scope predicates apply to their payload instead.
	scopeKey := "k"
	scope := &keys
	if q.ClusterID != nil {
		scopeKey = "e"
		scope = &values
	}
	addScope := func(column, operator string, value any) {
		*scope = append(*scope, scopeKey+"."+column+" "+operator+" "+bind(value))
	}
	if q.OrgID != uuid.Nil {
		addScope("org_id", "=", q.OrgID)
	} else if q.InstallationOnly {
		*scope = append(*scope, scopeKey+".org_id IS NULL")
	}
	if q.WorkspaceID != nil {
		addScope("workspace_id", "=", *q.WorkspaceID)
	}
	if q.ResourceID != nil {
		addScope("resource_id", "=", *q.ResourceID)
	}
	if q.ResourceIDs != nil {
		*scope = append(*scope, scopeKey+".resource_id = ANY("+bind(q.ResourceIDs)+"::uuid[])")
	}
	if q.ResourcesOnly {
		values = append(
			values,
			"EXISTS (SELECT 1 FROM resources r WHERE r.id=e.resource_id AND r.workspace_id=e.workspace_id)",
		)
	}
	if q.EnvironmentID != nil {
		addScope("environment_id", "=", *q.EnvironmentID)
	}
	if q.DeploymentID != nil {
		id := bind(*q.DeploymentID)
		*scope = append(*scope, `(`+scopeKey+`.deployment_id = `+id+` OR (`+scopeKey+`.subject_type='build'
            AND `+scopeKey+`.subject_id=(SELECT d.build_id FROM deployment_requests d WHERE d.id=`+id+`)))`)
	}
	if q.Start != nil {
		addScope("occurred_at", ">=", *q.Start)
	}
	if q.End != nil {
		addScope("occurred_at", "<", *q.End)
	}
	if q.Filter.RequestID != "" {
		addScope("request_id", "=", q.Filter.RequestID)
	}
	keys = append(keys, q.cursorPredicates(bind)...)

	types := q.eventTypes()
	if types != nil {
		switch len(types) {
		case 0:
			keys = append(keys, "false")
		case 1:
			addKey(typeColumn, "=", types[0])
		default:
			if q.ClusterID == nil {
				// Public custom plans retain the actual type-array selectivity. A correlated
				// unnest value hides rare/absent types and can select a global seq-index scan.
				keys = append(keys, typeColumn+" = ANY("+bind(types)+"::text[])")
			} else {
				keys = append(keys, typeColumn+" = selected_type.type")
			}
		}
	}
	addValues("event_severity(e.type,e.data)", q.Filter.Severities)
	addValues("event_region(e.data)", q.Filter.Regions)
	addValues("e.reason", q.Filter.Reasons)
	addValues("e.producer_type::text", q.Filter.Producers)
	if len(q.Filter.Resources) > 0 {
		resources := bind(q.Filter.Resources)
		values = append(values, `EXISTS (SELECT 1 FROM resources r WHERE r.id=e.resource_id
            AND (r.name=ANY(`+resources+`::text[]) OR r.slug=ANY(`+resources+`::text[])))`)
	}
	if q.Filter.Query != "" {
		query := bind(q.Filter.Query)
		values = append(values, `(position(lower(`+query+`) IN lower(concat_ws(' ',
            event_title(e.type,e.data),e.type,e.message,e.reason,e.data::text)))>0
            OR EXISTS (SELECT 1 FROM resources r WHERE r.id=e.resource_id
                AND position(lower(`+query+`) IN lower(concat_ws(' ',r.name,r.slug)))>0))`)
	}
	order, finalOrder := "k.seq DESC", "e.seq DESC"
	if publicationOrder {
		order, finalOrder = "k.stream_position", "e.stream_position"
	}
	from := relation + " k"
	predicates := values
	if q.ClusterID == nil {
		keySQL := "SELECT k.seq,k.stream_position FROM " + from
		if len(keys) > 0 {
			keySQL += " WHERE " + strings.Join(keys, " AND ")
		}
		from = "(" + keySQL + " ORDER BY " + order + " OFFSET 0) k"
	} else {
		keys = append(keys, values...)
		predicates = keys
	}
	sql := "SELECT " + eventColumns + " FROM " + from + ` CROSS JOIN LATERAL (
        SELECT payload.* FROM events payload WHERE payload.seq=k.seq OFFSET 0
    ) e`
	if len(predicates) > 0 {
		sql += " WHERE " + strings.Join(predicates, " AND ")
	}

	// The server's integer read budget is SQL structure, not a filter value. Literalizing it lets
	// generic plans cost small pages correctly instead of assuming 10% of the selected history.
	limit := strconv.FormatInt(int64(q.Limit), 10)
	sql += " ORDER BY " + order + " LIMIT " + limit
	if q.ClusterID != nil && len(types) > 1 {
		// Each disjoint type contributes at most the requested top K after ALL filters. Their
		// merged top K is exact, without sorting or looking up the full multi-type history.
		sql = "SELECT e.* FROM unnest(" + bind(
			types,
		) + "::text[]) selected_type(type) CROSS JOIN LATERAL (" + sql + ") e ORDER BY " + finalOrder + " LIMIT " + limit
	}
	return sql, args
}

// A nil result is unrestricted; a non-nil empty intersection selects no events.
func (q Query) eventTypes() []string {
	if len(q.Types) == 0 && len(q.Filter.Types) == 0 {
		return nil
	}
	types := slices.Clone(q.Types)
	if len(q.Types) == 0 {
		types = slices.Clone(q.Filter.Types)
	} else if len(q.Filter.Types) > 0 {
		types = slices.DeleteFunc(types, func(value string) bool { return !slices.Contains(q.Filter.Types, value) })
	}
	slices.Sort(types)
	return slices.Compact(types)
}

func (q Query) cursorPredicates(bind func(any) string) []string {
	var keys []string
	if q.Stream && q.AfterPosition == nil {
		q.AfterPosition = new(int64)
	}
	if q.AfterPosition != nil {
		keys = append(keys, "k.stream_position > "+bind(*q.AfterPosition))
		if q.ClusterID != nil && *q.AfterPosition >= 0 {
			// This follows from the bound value, and exposes the partial published index to generic
			// plans that cannot infer it from a parameter. Negative cursors keep their full range.
			keys = append(keys, "k.stream_position > 0")
		}
	}
	if q.BeforeSeq > 0 {
		keys = append(keys, "k.seq < "+bind(q.BeforeSeq))
	}
	return keys
}

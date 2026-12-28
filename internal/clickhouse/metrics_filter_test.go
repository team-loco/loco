package clickhouse

import (
	"slices"
	"strings"
	"testing"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/internal/logquery"
	"github.com/team-loco/loco/internal/systemtenant"
)

func TestValidateMetricsFilter(t *testing.T) {
	const noText = "metrics have no message to search; filter by key:value"
	for query, want := range map[string]string{
		"":                                       "",
		"resource:web -(region:us-* OR code:>1)": "",
		"cluster:>5":                             "",
		"resource:web timeout":                   noText + " at position 14",
		`é:1 k:v -(a:b OR "two words") later`:    noText + " at position 18",
		"resource:web -@user.id:42":              "metrics have no message; write attributes as key:value at position 15",
		"loco.workspace.id:w":                    "loco.workspace.id is reserved; filter by resource or region at position 1",
		"code:1 resource:>5":                     "resource does not compare numbers at position 8",
		"replica:>5":                             "replica does not compare numbers at position 1",
		"replica:web-* -(a:b OR level:error)":    "level does not apply to metrics at position 24",
		"span:GET":                               "span does not apply to metrics at position 1",
		"region:1..2":                            "region does not compare numbers at position 1",
	} {
		err := ValidateMetricsFilter(mustParse(t, query))
		if (want == "" && err != nil) || (want != "" && (err == nil || err.Error() != want)) {
			t.Errorf("ValidateMetricsFilter(%q) = %v, want %q", query, err, want)
		}
	}
}

func metricsFilterCase(workspace, metric string, query logquery.Expr) *MetricsQuery {
	return &MetricsQuery{
		QueryMetricsParams: &observabilityv1.QueryMetricsParams{MetricName: metric},
		WorkspaceID:        workspace,
		Filter:             MetricsFilter{Query: query, Resources: testResourceNames()},
	}
}

func TestMetricsFilterReadsNamedFieldsFromTheirColumns(t *testing.T) {
	const system = systemtenant.WorkspaceID
	for _, tc := range []struct {
		workspace, query, sql string
		args                  []any
	}{
		{testWorkspaceID, "replica:web-*", "startsWith(Replica, ?)", []any{"web-"}},
		{
			testWorkspaceID, "region:NYC", "(ResourceAttributes[?] = ? OR ResourceAttributes[?] = ?)",
			[]any{regionAttribute, "NYC", regionAttribute, "nyc"},
		},
		{system, "-component:loco-api", "NOT ServiceName = ?", []any{"loco-api"}},
		{system, "cluster:us-*", "startsWith(ClusterId, ?)", []any{"us-"}},
		{system, "node:n1", "NodeName = ?", []any{"n1"}},
	} {
		query := mustParse(t, tc.query)
		if tc.workspace == system {
			query = SystemFields(query)
		}
		b := &positionalBinder{}
		sql := metricsFilterSQL(metricsFilterCase(tc.workspace, "m", query), b)
		if sql != tc.sql || !slices.Equal(b.args, tc.args) {
			t.Errorf("%s compiled to %s %q, want %s %q", tc.query, sql, b.args, tc.sql, tc.args)
		}
	}
}

func FuzzMetricsFilterSQLBindsEveryValue(f *testing.F) {
	for _, seed := range []string{
		`path:"/a:b" OR -code:err*`, `resource:web* -(region:us-* OR code:200..299)`,
		`user.name:"o'brien" empty:"" component:"'; DROP TABLE otel_metrics_gauge; --"`,
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, query string) {
		expr, err := logquery.Parse(query)
		if err != nil || expr == nil || ValidateMetricsFilter(expr) != nil {
			return
		}
		b := &positionalBinder{}
		sql := metricsFilterSQL(metricsFilterCase(testWorkspaceID, "m", expr), b)
		if placeholders := strings.Count(sql, "?"); placeholders != len(b.args) {
			t.Fatalf("%q compiled to %d placeholders for %d arguments: %s", query, placeholders, len(b.args), sql)
		}
		if strings.ContainsAny(sql, "'\"`\\;") {
			t.Fatalf("%q compiled to SQL with a literal: %s", query, sql)
		}
	})
}

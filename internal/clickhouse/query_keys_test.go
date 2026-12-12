package clickhouse

import (
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/team-loco/loco/internal/logquery"
)

// testdata/query-keys.json is also read by web/src/pages/observability/query.test.ts.
func TestQueryKeyCases(t *testing.T) {
	raw, err := os.ReadFile("testdata/query-keys.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Input struct {
			Key  string `json:"key"`
			View string `json:"view"`
		} `json:"input"`
		Want string `json:"want"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("no cases")
	}
	for _, test := range cases {
		if got := queryKeyKind(test.Input.Key, test.Input.View); got != test.Want {
			t.Errorf("%s key %q is %s, want %s", test.Input.View, test.Input.Key, got, test.Want)
		}
	}
}

// queryKeyKind says how a query treats key in view: a built-in field, an attribute Loco reserves,
// text that cannot be a key, or a plain attribute.
func queryKeyKind(key, view string) string {
	builtin, validate := logFields, ValidateLogFilter
	if view == "traces" {
		builtin, validate = traceFields, ValidateTraceFilter
	}
	if builtin[key] {
		return "builtin"
	}
	expr, err := logquery.Parse(key + ":x")
	field, ok := expr.(logquery.Field)
	readsAsKey := ok && field.Key == key
	if err != nil || !readsAsKey {
		return "invalid"
	}
	if errors.Is(validate(expr), ErrReservedKey) {
		return "reserved"
	}
	return "attribute"
}

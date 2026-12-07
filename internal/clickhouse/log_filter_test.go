package clickhouse

import (
	"reflect"
	"strings"
	"testing"

	"github.com/team-loco/loco/internal/logquery"
)

func FuzzLogFilterSQLBindsEveryValue(f *testing.F) {
	for _, seed := range []string{
		`path:"/a:b" OR -level:err*`, "status:200..299 (resource:web* OR timeout)",
		`"'; DROP TABLE otel_logs; --"`, "trace:ABC* -region:us-* replica:web-1 build:b run:r",
		`user.name:"o'brien" @roles[0]:admin ms:>=1e3`, `-@a.b[2].c:x* @n:1..2 @user.name:"o'brien"`,
	} {
		f.Add(seed)
	}
	resources := []ResourceName{{ID: testResourceID, Name: "web"}}
	f.Fuzz(func(t *testing.T, query string) {
		expr, err := logquery.Parse(query)
		if err != nil || expr == nil {
			return
		}
		b := &positionalBinder{}
		sql := strings.ReplaceAll(logFilterSQL(expr, LogNames{Resources: resources}, b), levelColumn, "level")
		if placeholders := strings.Count(sql, "?"); placeholders != len(b.args) {
			t.Fatalf("%q compiled to %d placeholders for %d arguments: %s", query, placeholders, len(b.args), sql)
		}
		if strings.ContainsAny(sql, "'\"`\\;") {
			t.Fatalf("%q compiled to SQL with a literal: %s", query, sql)
		}
	})
}

func TestValidateLogFilterRejectsReservedKeysAndNumbersOnLogFields(t *testing.T) {
	const reservedWorkspace = "loco.workspace.id is reserved; filter by resource, region or build"
	for query, want := range map[string]string{
		"level:error status:>=500":                   "",
		"a (loco.workspace.id:w)":                    reservedWorkspace + " at position 4",
		"-level:>1":                                  "level does not compare numbers at position 2",
		"level:custom":                               "level is error, warn, info or debug at position 1",
		"level:warn* level:Warning level:FATAL":      "",
		"region:1..2":                                "region does not compare numbers at position 1",
		"run:0199b6c4*":                              "run takes a whole run ID at position 1",
		"@level:custom @loco.workspace.id:w @run:r*": "",
	} {
		expr, err := logquery.Parse(query)
		if err != nil {
			t.Fatal(err)
		}
		err = ValidateLogFilter(expr)
		if (want == "" && err != nil) || (want != "" && (err == nil || err.Error() != want)) {
			t.Errorf("ValidateLogFilter(%q) = %v, want %q", query, err, want)
		}
	}
}

func TestLogFilterSQLReadsPathsFromTheMessageAndKeysFromAttributes(t *testing.T) {
	for _, tc := range []struct {
		query string
		sql   string
		args  []any
	}{
		{
			"@user.id:42",
			"(hasAllTokens(lower(Body), [?, ?, ?]) AND JSONExtractString(Body, ?, ?) = ?)",
			[]any{"user", "id", "42", "user", "id", "42"},
		},
		{
			"@roles[1]:Admin*",
			"(hasAllTokens(lower(Body), [?]) AND startsWith(JSONExtractString(Body, ?, ?), ?))",
			[]any{"roles", "roles", int64(2), "Admin"},
		},
		{
			"@ms:>100",
			"(hasAllTokens(lower(Body), [?]) AND ifNull(toFloat64OrNull(JSONExtractString(Body, ?)) > ?, 0))",
			[]any{"ms", "ms", float64(100)},
		},
	} {
		b := &positionalBinder{}
		sql := logFilterSQL(mustParse(t, tc.query), LogNames{}, b)
		if sql != tc.sql || !reflect.DeepEqual(b.args, tc.args) {
			t.Errorf("%q compiled to %s with %v, want %s with %v", tc.query, sql, b.args, tc.sql, tc.args)
		}
	}
	sql := logFilterSQL(mustParse(t, "http.method:GET"), LogNames{}, &positionalBinder{})
	if strings.Contains(sql, "Body") || !strings.Contains(sql, "LogAttributes[?]") {
		t.Errorf("http.method:GET compiled to %s, want a match on the log attribute", sql)
	}
}

func TestMessageWordsLeaveOutTextEncodersRewrite(t *testing.T) {
	for query, want := range map[string]string{
		"@user.id:abc-42":             "user id abc 42",
		"@User_Name:Ada":              "user name ada",
		"@path:/api/v1*":              "path api",
		"@path:/api/*":                "path api",
		`@lt:"say <hi>"`:              "lt",
		`@apostrophe:"don't"`:         "apostrophe",
		"@accent:café":                "accent",
		`@backslash:"a\\b"`:           "backslash",
		"@amount:1.50":                "amount",
		"@total:1e3":                  "total",
		"@user.id:4242":               "user id 4242",
		"@delta:-7":                   "delta 7",
		"@ms:>1":                      "ms",
		"@tags[0]:x":                  "tags x",
		"@naïve:yes":                  "yes",
		`@note:"two words, one note"`: "note two words one note",
	} {
		field, ok := mustParse(t, query).(logquery.Field)
		if !ok {
			t.Fatalf("%s is not a field", query)
		}
		if got := strings.Join(messageWords(field), " "); got != want {
			t.Errorf("messageWords(%s) = %q, want %q", query, got, want)
		}
	}
}

package clickhouse

import (
	"slices"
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
	resources := testResourceNames()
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
	for query, message := range map[string]bool{
		"@user.id:42":      true,
		"@roles[1]:Admin*": true,
		"@ms:>100":         true,
		"http.method:GET":  false,
		"-user.name:ada":   false,
	} {
		sql := logFilterSQL(mustParse(t, query), LogNames{}, &positionalBinder{})
		readsBody := strings.Contains(sql, "Body")
		readsAttributes := strings.Contains(sql, "LogAttributes")
		if readsBody != message || readsAttributes == message {
			t.Errorf("%s compiled to %s; want it to read the message: %v", query, sql, message)
		}
	}
}

func TestMessageWordsLeaveOutTextEncodersRewrite(t *testing.T) {
	for query, want := range map[string]string{
		"@user.id:abc-42":             "user id abc 42",
		"@User_Name:Ada":              "user name ada",
		"@path:/api/v1*":              "path api",
		"@path:/api/*":                "path api",
		`@lt:"say <hi>"`:              "",
		`@apostrophe:"don't"`:         "",
		"@accent:café":                "",
		`@backslash:"a\\b"`:           "",
		"@amount:1.50":                "",
		"@total:1e3":                  "",
		"@path:/api*":                 "",
		"@user.id:4242":               "user id 4242",
		"@delta:-7":                   "delta 7",
		"@ms:>1":                      "",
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

func TestLogFilterSQLMatchesTextAsWholeWords(t *testing.T) {
	const boundary = `[^0-9a-z\x{80}-\x{10ffff}]`
	for query, want := range map[string]struct {
		sql  string
		args []any
	}{
		"Timeout": {"(hasAllTokens(lower(Body), [?]))", []any{"timeout"}},
		"Café":    {"(hasAllTokens(lower(Body), [?]))", []any{"café"}},
		`"Connection reset"`: {
			"(hasAllTokens(lower(Body), [?, ?]) AND match(lower(Body), ?))",
			[]any{"connection", "reset", "(?:^|" + boundary + ")connection reset(?:" + boundary + "|$)"},
		},
		"100%": {
			"(hasAllTokens(lower(Body), [?]) AND match(lower(Body), ?))",
			[]any{"100", "(?:^|" + boundary + ")100%"},
		},
		`"a.b"`: {
			"(hasAllTokens(lower(Body), [?, ?]) AND match(lower(Body), ?))",
			[]any{"a", "b", "(?:^|" + boundary + `)a\.b(?:` + boundary + "|$)"},
		},
		"%": {"(match(lower(Body), ?))", []any{"%"}},
	} {
		b := &positionalBinder{}
		sql := logFilterSQL(mustParse(t, query), LogNames{}, b)
		if sql != want.sql || !slices.Equal(b.args, want.args) {
			t.Errorf("%s compiled to %s %q, want %s %q", query, sql, b.args, want.sql, want.args)
		}
	}
}

func testResourceNames() []ResourceName {
	return []ResourceName{{ID: testResourceID, Name: "web"}, {ID: testWorkerResourceID, Name: "worker"}}
}

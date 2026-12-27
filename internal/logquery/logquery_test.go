package logquery

import (
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

const (
	expectedTerm = "expected a term"
	starNotAtEnd = "* only ends a prefix"
	statusKey    = "status"
	badIndex     = "expected [index] with a number"
)

func TestParse(t *testing.T) {
	eq := func(key, value string) Field { return Field{Key: key, Value: value} }
	at := func(value string, path ...Step) Field { return Field{Path: path, Value: value} }
	key := func(name string) Step { return Step{Key: name} }
	for _, tc := range []struct {
		query string
		want  Expr
	}{
		{"", nil},
		{"   ", nil},
		{"timeout", Text{Value: "timeout"}},
		{`"payment failed"`, Text{Value: "payment failed"}},
		{`"say \"hi\" \\ bye"`, Text{Value: `say "hi" \ bye`}},
		{"café 東京", And{Terms: []Expr{Text{Value: "café"}, Text{Value: "東京"}}}},
		{"level:error", eq("level", "error")},
		{`path:"/a:b"`, eq("path", "/a:b")},
		{"path:/api/v1", eq("path", "/api/v1")},
		{"path:/api/*", Field{Key: "path", Match: Prefix, Value: "/api/"}},
		{`path:"/api/*"`, eq("path", "/api/*")},
		{"http.method:GET", eq("http.method", "GET")},
		{"loco.io/build-id:b1", eq("loco.io/build-id", "b1")},
		{"_private:x", eq("_private", "x")},
		{"status:>499", Field{Key: statusKey, Match: Greater, Low: 499, High: 499}},
		{"status:>=500", Field{Key: statusKey, Match: GreaterOrEqual, Low: 500, High: 500}},
		{"ms:<1.5", Field{Key: "ms", Match: Less, Low: 1.5, High: 1.5}},
		{"ms:<=-2", Field{Key: "ms", Match: LessOrEqual, Low: -2, High: -2}},
		{"status:200..299", Field{Key: statusKey, Match: Between, Low: 200, High: 299}},
		{"-level:debug", Not{Term: eq("level", "debug")}},
		{"@level:error", at("error", key("level"))},
		{"@user.id:42", at("42", key("user"), key("id"))},
		{"@User.ID:7", at("7", key("User"), key("ID"))},
		{"@roles[0]:admin", at("admin", key("roles"), Step{Index: 0})},
		{"@matrix[1][2]:x", at("x", key("matrix"), Step{Index: 1}, Step{Index: 2})},
		{"@items[3].sku:A-1", at("A-1", key("items"), Step{Index: 3}, key("sku"))},
		{"@http-request/path:/a*", Field{Path: []Step{key("http-request/path")}, Match: Prefix, Value: "/a"}},
		{"@ms:100..200", Field{Path: []Step{key("ms")}, Match: Between, Low: 100, High: 200}},
		{"-@level:debug", Not{Term: at("debug", key("level"))}},
		{"a b OR c", Or{Terms: []Expr{And{Terms: []Expr{Text{Value: "a"}, Text{Value: "b"}}}, Text{Value: "c"}}}},
		{"a AND b OR c AND d", Or{Terms: []Expr{
			And{Terms: []Expr{Text{Value: "a"}, Text{Value: "b"}}},
			And{Terms: []Expr{Text{Value: "c"}, Text{Value: "d"}}},
		}}},
		{"a (b OR c)", And{Terms: []Expr{Text{Value: "a"}, Or{Terms: []Expr{Text{Value: "b"}, Text{Value: "c"}}}}}},
		{"-(a OR b)", Not{Term: Or{Terms: []Expr{Text{Value: "a"}, Text{Value: "b"}}}}},
		{"a or b and c", And{Terms: []Expr{
			Text{Value: "a"}, Text{Value: "or"}, Text{Value: "b"}, Text{Value: "and"}, Text{Value: "c"},
		}}},
		{"ORDER ANDROID", And{Terms: []Expr{Text{Value: "ORDER"}, Text{Value: "ANDROID"}}}},
		{"a OR(b)", Or{Terms: []Expr{Text{Value: "a"}, Text{Value: "b"}}}},
		{"key:value", eq("key", "value")},
		{"10:30", Text{Value: "10:30"}},
		{"level:", Text{Value: "level:"}},
		{"Error: connection refused", And{Terms: []Expr{
			Text{Value: "Error:"}, Text{Value: "connection"}, Text{Value: "refused"},
		}}},
		{"failed: retry", And{Terms: []Expr{Text{Value: "failed:"}, Text{Value: "retry"}}}},
		{"(slow OR Error:)", Or{Terms: []Expr{Text{Value: "slow"}, Text{Value: "Error:"}}}},
		{"localhost:8080", eq("localhost", "8080")},
		{"@roles[2147483647]:x", at("x", key("roles"), Step{Index: 2147483647})},
		{"http://example.com", eq("http", "//example.com")},
		{`"http://example.com"`, Text{Value: "http://example.com"}},
		{"a[0]:b", Text{Value: "a[0]:b"}},
		{"user@example.com", Text{Value: "user@example.com"}},
		{"user@example.com:x", Text{Value: "user@example.com:x"}},
		{"--a", Not{Term: Not{Term: Text{Value: "a"}}}},
	} {
		got, err := Parse(tc.query)
		if err != nil {
			t.Errorf("Parse(%q) error: %v", tc.query, err)
			continue
		}
		if !reflect.DeepEqual(withoutPositions(got), tc.want) {
			t.Errorf("Parse(%q) = %#v, want %#v", tc.query, got, tc.want)
		}
	}
}

func TestParseRejects(t *testing.T) {
	for _, tc := range []struct {
		query    string
		position int
		message  string
	}{
		{"(a OR b", 1, "unclosed ("},
		{"a OR b)", 7, `unexpected ")"`},
		{")", 1, expectedTerm},
		{"()", 2, expectedTerm},
		{"a OR", 5, expectedTerm},
		{"OR a", 1, expectedTerm},
		{"AND a", 1, expectedTerm},
		{"a AND OR b", 7, expectedTerm},
		{"- a", 2, "expected a term after -"},
		{`"open`, 1, "unclosed quote"},
		{`""`, 1, "empty phrase"},
		{`"bad \n escape"`, 7, `expected \" or \\ after \`},
		{"@", 2, "expected a key after @"},
		{"@level", 7, "expected : after @level"},
		{"@roles[0]", 10, "expected : after @roles[0]"},
		{"@level:", 8, "expected a value after @level:"},
		{"path:/a:b", 6, "quote values that contain :"},
		{`path:a"b`, 6, "quote the whole value"},
		{"path:*api", 6, starNotAtEnd},
		{"path:/a*b", 8, starNotAtEnd},
		{"@path:*", 7, starNotAtEnd},
		{"status:>abc", 9, `expected a number, got "abc"`},
		{"status:>", 9, `expected a number, got ""`},
		{"@status:>NaN", 10, "expected a number"},
		{"status:1..x", 8, "write a range as 1..9, or quote values that contain .."},
		{"status:..5", 8, "write a range as 1..9"},
		{"path:../etc", 6, "quote values that contain .."},
		{"status:9..1", 8, "range starts above its end"},
		{"@roles[]:x", 7, badIndex},
		{"@roles[a]:x", 7, badIndex},
		{"@roles[2147483648]:x", 7, badIndex},
		{"@a[9223372036854775807]:x", 3, badIndex},
		{"@[0]:x", 2, "expected a key before ["},
		{"@user.:x", 7, "expected a key after ."},
		{"@user..id:x", 7, "expected a key after ."},
		{"@.id:x", 2, "expected a key after @"},
		{strings.Repeat("(", maxDepth+1) + "a" + strings.Repeat(")", maxDepth+1), maxDepth + 2, "nests deeper than"},
		{strings.Repeat("-", maxDepth+1) + "a", maxDepth + 2, "nests deeper than"},
		{strings.Repeat("a ", maxTerms+1), 2*maxTerms + 2, "more than"},
		{strings.Repeat("a", MaxLength+1), 1, "longer than"},
		{"\xff", 1, "not valid UTF-8"},
	} {
		_, err := Parse(tc.query)
		var syntax *SyntaxError
		if !errors.As(err, &syntax) {
			t.Errorf("Parse(%q) error = %v, want a SyntaxError", tc.query, err)
			continue
		}
		if syntax.Position != tc.position || !strings.Contains(syntax.Message, tc.message) {
			t.Errorf(
				"Parse(%q) = %q at %d, want %q at %d",
				tc.query,
				syntax.Message,
				syntax.Position,
				tc.message,
				tc.position,
			)
		}
	}
}

func TestQuoteRoundTrips(t *testing.T) {
	for _, value := range []string{"plain", "with space", `say "hi"`, `back\slash`, "/a:b", "-neg", "a*", "1..2", "é 東京"} {
		got, err := Parse("k:" + Quote(value) + " @k:" + Quote(value) + " " + Quote(value))
		want := And{Terms: []Expr{
			Field{Key: "k", Value: value}, Field{Path: []Step{{Key: "k"}}, Value: value}, Text{Value: value},
		}}
		if err != nil || !reflect.DeepEqual(withoutPositions(got), want) {
			t.Errorf("Quote(%q) parses to %#v, %v", value, got, err)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, seed := range []string{
		"", "a b OR c", `path:"/a:b"`, "-(level:error OR level:warn) timeout", "status:200..299",
		"@roles[0].name:admin", "@ms:>=1.5 path:/api/*", `"quoted \"phrase\""`, "(((a)))", "a AND -b",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, query string) {
		expr, err := Parse(query)
		var syntax *SyntaxError
		if err != nil {
			if !errors.As(err, &syntax) {
				t.Fatalf("Parse(%q) error %v is not a SyntaxError", query, err)
			}
			if syntax.Position < 1 || syntax.Position > utf8.RuneCountInString(query)+1 {
				t.Fatalf("Parse(%q) position %d is outside the query", query, syntax.Position)
			}
			return
		}
		if expr == nil {
			return
		}
		formatted := format(expr)
		again, err := Parse(formatted)
		if err != nil {
			if errors.As(err, &syntax) &&
				(strings.Contains(syntax.Message, "nests deeper") || strings.Contains(syntax.Message, "longer than")) {
				return
			}
			t.Fatalf("Parse(%q) of the formatted %q: %v", formatted, query, err)
		}
		if !reflect.DeepEqual(withoutPositions(again), withoutPositions(expr)) {
			t.Fatalf("Parse(%q) = %#v, want %#v from %q", formatted, again, expr, query)
		}
	})
}

// format prints expr so that Parse returns it again.
func format(expr Expr) string {
	number := func(value float64) string { return strconv.FormatFloat(value, 'g', -1, 64) }
	join := func(terms []Expr, separator string) string {
		parts := make([]string, len(terms))
		for i, term := range terms {
			parts[i] = format(term)
		}
		return "(" + strings.Join(parts, separator) + ")"
	}
	switch expr := expr.(type) {
	case And:
		return join(expr.Terms, " ")
	case Or:
		return join(expr.Terms, " OR ")
	case Not:
		return "-" + format(expr.Term)
	case Text:
		return Quote(expr.Value)
	case Field:
		value := map[Match]string{
			Equal:          Quote(expr.Value),
			Prefix:         expr.Value + "*",
			Greater:        ">" + number(expr.Low),
			GreaterOrEqual: ">=" + number(expr.Low),
			Less:           "<" + number(expr.Low),
			LessOrEqual:    "<=" + number(expr.Low),
			Between:        number(expr.Low) + ".." + number(expr.High),
		}[expr.Match]
		if expr.Path != nil {
			return "@" + pathText(expr.Path) + ":" + value
		}
		return expr.Key + ":" + value
	}
	panic("unknown expression")
}

// pathText writes path as a query writes it, as in user.id or roles[0].
func pathText(path []Step) string {
	var text strings.Builder
	for i, step := range path {
		switch {
		case step.Key == "":
			text.WriteString("[" + strconv.Itoa(step.Index) + "]")
		case i > 0:
			text.WriteString("." + step.Key)
		default:
			text.WriteString(step.Key)
		}
	}
	return text.String()
}

// withoutPositions clears every Field's position, which formatting moves.
func withoutPositions(expr Expr) Expr {
	strip := func(terms []Expr) []Expr {
		cleared := make([]Expr, len(terms))
		for i, term := range terms {
			cleared[i] = withoutPositions(term)
		}
		return cleared
	}
	switch expr := expr.(type) {
	case And:
		return And{Terms: strip(expr.Terms)}
	case Or:
		return Or{Terms: strip(expr.Terms)}
	case Not:
		return Not{Term: withoutPositions(expr.Term)}
	case Field:
		expr.Position = 0
		return expr
	case Text:
		expr.Position = 0
		return expr
	}
	return expr
}

func TestCheckTermsReportsTheFirstTermInQueryOrder(t *testing.T) {
	for query, want := range map[string]int{
		`é:1 k:v -(a:b OR "two words") later`: 18,
		"k:v -late":                           6,
		"k:v (a:b OR -c:d)":                   0,
	} {
		expr, err := Parse(query)
		if err != nil {
			t.Fatal(err)
		}
		got := 0
		err = CheckTerms(expr, func(term Expr) error {
			text, ok := term.(Text)
			if !ok {
				return nil
			}
			got = text.Position
			return errors.New("text")
		})
		if got != want || (err != nil) != (want > 0) {
			t.Errorf("%s: first text at %d, want %d", query, got, want)
		}
	}
}

func TestFieldPositionCountsCharacters(t *testing.T) {
	expr, err := Parse(`é (a OR -@k:v) k:v`)
	if err != nil {
		t.Fatal(err)
	}
	and, ok := expr.(And)
	if !ok {
		t.Fatalf("Parse = %#v, want an And", expr)
	}
	terms := and.Terms
	path, ok := terms[1].(Or).Terms[1].(Not).Term.(Field)
	if !ok || path.Position != 10 {
		t.Fatalf("@k position = %d, want 10", path.Position)
	}
	if key, ok := terms[2].(Field); !ok || key.Position != 16 {
		t.Fatalf("k position = %d, want 16", key.Position)
	}
}

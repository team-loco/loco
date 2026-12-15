package events_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"

	"github.com/team-loco/loco/api/events"
)

// The type constants are read from events.go, so a new constant without an entry in Types fails here.
func TestEveryEventTypeConstantHasALabel(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "events.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST || gen.Doc.Text() != "Operational event types.\n" {
			continue
		}
		ast.Inspect(gen, func(node ast.Node) bool {
			if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING {
				name, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatal(err)
				}
				names = append(names, name)
			}
			return true
		})
	}
	if len(names) == 0 {
		t.Fatal("found no operational event type constants in events.go")
	}
	for _, name := range names {
		if got := events.Title(name, ""); got == name {
			t.Errorf("event type %q has no label in events.Types", name)
		}
	}
	if len(names) != len(events.Types) {
		t.Errorf("events.go declares %d event type constants, events.Types holds %d", len(names), len(events.Types))
	}
}

func TestTitle(t *testing.T) {
	const region, unknown = "us-va-1", "unknown.type"
	for _, tc := range []struct{ typ, region, want string }{
		{events.ResourceDegraded, region, "Degraded in " + region},
		{events.DeploymentFailed, "us-ca-1, us-va-1", "Deploy failed in us-ca-1, us-va-1"},
		{events.ResourceRecovered, "", "Recovered"},
		{events.BuildFailed, region, "Build failed"},
		{unknown, region, unknown},
	} {
		if got := events.Title(tc.typ, tc.region); got != tc.want {
			t.Errorf("Title(%q, %q) = %q, want %q", tc.typ, tc.region, got, tc.want)
		}
	}
}

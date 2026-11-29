package events

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestTypesListsEveryEventTypeConstant(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "events.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatalf("parse events.go: %v", err)
	}
	var declared []string
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST || !strings.HasPrefix(gen.Doc.Text(), "Operational event types") {
			continue
		}
		ast.Inspect(gen, func(n ast.Node) bool {
			lit, isLit := n.(*ast.BasicLit)
			if !isLit || lit.Kind != token.STRING {
				return true
			}
			name, unquoteErr := strconv.Unquote(lit.Value)
			if unquoteErr != nil {
				t.Fatalf("unquote %s: %v", lit.Value, unquoteErr)
			}
			declared = append(declared, name)
			return true
		})
	}
	got := slices.Sorted(slices.Values(Types))
	if want := slices.Sorted(slices.Values(declared)); len(want) == 0 || !slices.Equal(got, want) {
		t.Fatalf("Types = %v, want every constant in the event type block: %v", got, want)
	}
}

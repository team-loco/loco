package audit

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"testing"
)

func TestActionsListsEveryActionConstant(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "actions.go", nil, 0)
	if err != nil {
		t.Fatalf("parse actions.go: %v", err)
	}
	var declared []string
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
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
	got := slices.Sorted(slices.Values(Actions))
	if want := slices.Sorted(slices.Values(declared)); !slices.Equal(got, want) {
		t.Fatalf("Actions = %v, want every constant in actions.go: %v", got, want)
	}
}

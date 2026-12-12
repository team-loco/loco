package logquery

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

type termsField struct {
	Neg   bool   `json:"neg"`
	Key   string `json:"key"`
	Value string `json:"value"`
}

type termsShape struct {
	Fields []termsField `json:"fields"`
	Words  []string     `json:"words"`
}

// testdata/terms.json is also read by web/src/pages/observability/query.test.ts.
func TestTermsCases(t *testing.T) {
	raw, err := os.ReadFile("testdata/terms.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Input string     `json:"input"`
		Want  termsShape `json:"want"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("no cases")
	}
	for _, test := range cases {
		expr, err := Parse(test.Input)
		if err != nil {
			t.Errorf("Parse(%q): %v", test.Input, err)
			continue
		}
		got := shapeOf(expr)
		if !reflect.DeepEqual(got, test.Want) {
			t.Errorf("Parse(%q) = %+v, want %+v", test.Input, got, test.Want)
		}
	}
}

// shapeOf lists the fields and free words of a query whose terms are joined by spaces.
func shapeOf(expr Expr) termsShape {
	shape := termsShape{Fields: []termsField{}, Words: []string{}}
	terms := []Expr{expr}
	if and, ok := expr.(And); ok {
		terms = and.Terms
	}
	for _, term := range terms {
		neg := false
		if not, ok := term.(Not); ok {
			neg, term = true, not.Term
		}
		switch term := term.(type) {
		case Field:
			shape.Fields = append(shape.Fields, termsField{Neg: neg, Key: fieldName(term), Value: fieldValue(term)})
		case Text:
			shape.Words = append(shape.Words, term.Value)
		}
	}
	return shape
}

func fieldName(field Field) string {
	if field.Path == nil {
		return field.Key
	}
	var name strings.Builder
	name.WriteByte('@')
	for i, step := range field.Path {
		switch {
		case step.Key != "":
			if i > 0 {
				name.WriteByte('.')
			}
			name.WriteString(step.Key)
		default:
			fmt.Fprintf(&name, "[%d]", step.Index)
		}
	}
	return name.String()
}

func fieldValue(field Field) string {
	number := func(n float64) string { return strconv.FormatFloat(n, 'f', -1, 64) }
	switch field.Match {
	case Prefix:
		return field.Value + "*"
	case Greater:
		return ">" + number(field.Low)
	case GreaterOrEqual:
		return ">=" + number(field.Low)
	case Less:
		return "<" + number(field.Low)
	case LessOrEqual:
		return "<=" + number(field.Low)
	case Between:
		return number(field.Low) + ".." + number(field.High)
	}
	return field.Value
}

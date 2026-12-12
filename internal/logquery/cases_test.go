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

type termsWord struct {
	Neg  bool   `json:"neg"`
	Text string `json:"text"`
}

type termsShape struct {
	Fields []termsField `json:"fields"`
	Words  []termsWord  `json:"words"`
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

// shapeOf lists the fields and free words of expr in query order; Value is the value as the
// console writes it, quoted when a bare value would mean something else.
func shapeOf(expr Expr) termsShape {
	shape := termsShape{Fields: []termsField{}, Words: []termsWord{}}
	collect(expr, false, &shape)
	return shape
}

func collect(expr Expr, neg bool, shape *termsShape) {
	switch expr := expr.(type) {
	case And:
		for _, term := range expr.Terms {
			collect(term, neg, shape)
		}
	case Or:
		for _, term := range expr.Terms {
			collect(term, neg, shape)
		}
	case Not:
		collect(expr.Term, !neg, shape)
	case Field:
		shape.Fields = append(shape.Fields, termsField{Neg: neg, Key: fieldName(expr), Value: fieldValue(expr)})
	case Text:
		shape.Words = append(shape.Words, termsWord{Neg: neg, Text: expr.Value})
	}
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
	if field.Value == "" || strings.ContainsAny(field.Value, " \t\n\"():*<>") || strings.Contains(field.Value, "..") {
		return Quote(field.Value)
	}
	return field.Value
}

// Package filtersql compiles logquery terms into PostgreSQL conditions with bound arguments.
package filtersql

import (
	"strconv"
	"strings"

	"github.com/team-loco/loco/internal/logquery"
)

// Binder collects the arguments of a query and names each by its $n placeholder.
type Binder struct{ Args []any }

func (b *Binder) Bind(value any) string {
	b.Args = append(b.Args, value)
	return "$" + strconv.Itoa(len(b.Args))
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// Contains matches when one of values holds text, ignoring case. values is a subquery of one column.
func Contains(values, text string, b *Binder) string {
	return "EXISTS (SELECT 1 FROM " + values + " t(v) WHERE t.v ILIKE " +
		b.Bind("%"+likeEscaper.Replace(text)+"%") + ` ESCAPE '\')`
}

// AnyMatches matches when one of values equals the field's value or starts with it, ignoring case.
func AnyMatches(values string, field logquery.Field, b *Binder) string {
	return "EXISTS (SELECT 1 FROM " + values + " t(v) WHERE t.v ILIKE " + b.Bind(likePattern(field)) + ` ESCAPE '\')`
}

// ExactMatch compares column with the field's value, or its prefix, keeping case.
func ExactMatch(column string, field logquery.Field, b *Binder) string {
	if field.Match == logquery.Prefix {
		return column + " LIKE " + b.Bind(likePattern(field)) + ` ESCAPE '\'`
	}
	return column + " = " + b.Bind(field.Value)
}

// Compile compiles a validated query into a WHERE condition; term compiles its text and field terms.
// A term on a value a row lacks is NULL; negation reads NULL as false, so -@request:x keeps the rows
// without a request ID. Terms outside a negation stay plain comparisons the indexes serve.
func Compile(expr logquery.Expr, b *Binder, term func(logquery.Expr, *Binder) string) string {
	switch expr := expr.(type) {
	case logquery.And:
		return join(expr.Terms, " AND ", b, term)
	case logquery.Or:
		return join(expr.Terms, " OR ", b, term)
	case logquery.Not:
		return "NOT coalesce(" + Compile(expr.Term, b, term) + ", false)"
	}
	return term(expr, b)
}

func join(terms []logquery.Expr, operator string, b *Binder, term func(logquery.Expr, *Binder) string) string {
	parts := make([]string, len(terms))
	for i, t := range terms {
		parts[i] = Compile(t, b, term)
	}
	return "(" + strings.Join(parts, operator) + ")"
}

// ValidateFields rejects fields not in known and number comparisons, which no record field holds.
func ValidateFields(expr logquery.Expr, known map[string]bool) error {
	return logquery.CheckFields(expr, func(field logquery.Field) error {
		if !known[field.Key] {
			return &logquery.SyntaxError{Position: field.Position, Message: "unknown field @" + field.Key}
		}
		if field.Match != logquery.Equal && field.Match != logquery.Prefix {
			return &logquery.SyntaxError{
				Position: field.Position,
				Message:  "@" + field.Key + " does not compare numbers",
			}
		}
		return nil
	})
}

func likePattern(field logquery.Field) string {
	pattern := likeEscaper.Replace(field.Value)
	if field.Match == logquery.Prefix {
		pattern += "%"
	}
	return pattern
}

package clickhouse

import (
	"strings"
	"unicode"

	"github.com/team-loco/loco/internal/logquery"
)

// messageSQL matches an @path field against the value at its path in the line's JSON message. A line
// whose message is not JSON, or lacks the path, reads as no value: it matches no exact value, the
// empty one only on an empty string, and no prefix or number. The hasAllTokens check on the words the path and
// value put in the message lets the lower(Body) text index skip granules.
func messageSQL(field logquery.Field, b binder) string {
	var match []string
	if words := messageWords(field); len(words) > 0 {
		bound := make([]string, len(words))
		for i, word := range words {
			bound[i] = b.str(word)
		}
		match = append(match, "hasAllTokens(lower(Body), ["+strings.Join(bound, ", ")+"])")
	}
	if field.Match == logquery.Equal && field.Value == "" {
		match = append(match, "JSONType("+jsonPath(field.Path, b)+") = 'String'")
	}
	value := "JSONExtractString(" + jsonPath(field.Path, b) + ")"
	switch field.Match {
	case logquery.Equal:
		match = append(match, value+" = "+b.str(field.Value))
	case logquery.Prefix:
		match = append(match, "startsWith("+value+", "+b.str(field.Value)+")")
	default:
		match = append(match, "ifNull("+numberSQL("toFloat64OrNull("+value+")", field, b)+", 0)")
	}
	return "(" + strings.Join(match, " AND ") + ")"
}

// jsonPath writes the arguments of a ClickHouse JSON function that reads path in Body, binding each
// step through b.
func jsonPath(path []logquery.Step, b binder) string {
	args := []string{"Body"}
	for _, step := range path {
		if step.Key == "" {
			// JSON functions count array elements from 1.
			args = append(args, b.num(int64(step.Index)+1))
		} else {
			args = append(args, b.str(step.Key))
		}
	}
	return strings.Join(args, ", ")
}

// messageWords returns the lowercase words a JSON message holds whenever the field matches it: the
// words of an exact or prefix value, without a prefix's last, partial word, and of its path's keys.
// A field whose value adds no word gets none, since its keys alone appear in nearly every JSON line
// and the check would cost more than the granules it skips. Text a JSON encoder may write
// differently is left out: anything a common encoder escapes, such as non-ASCII letters, quotes, <
// and &, and a value that could be a number with a fraction or an exponent, which
// JSONExtractString rewrites (1.50 reads as 1.5). A whole number keeps its digits.
func messageWords(field logquery.Field) []string {
	if !canCheckWords(field) {
		return nil
	}
	value := tokens(field.Value)
	if field.Match == logquery.Prefix && isWordRune(rune(field.Value[len(field.Value)-1])) {
		value = value[:len(value)-1]
	}
	if len(value) == 0 {
		return nil
	}
	var words []string
	for _, step := range field.Path {
		if verbatim(step.Key) {
			words = append(words, tokens(step.Key)...)
		}
	}
	return append(words, value...)
}

// canCheckWords reports whether the field's value is exact or a prefix and a JSON encoder writes it
// as it is.
func canCheckWords(field logquery.Field) bool {
	exact := field.Match == logquery.Equal || field.Match == logquery.Prefix
	return exact && verbatim(field.Value) && !fractional(field.Value)
}

// fractional reports whether text could be a number with a fraction or an exponent.
func fractional(text string) bool {
	return strings.Trim(text, "0123456789.eE+-") == "" && strings.ContainsAny(text, ".eE+")
}

// verbatim reports whether JSON encoders write text as it is: ASCII letters and digits and
// punctuation none of them escape.
func verbatim(text string) bool {
	for _, r := range text {
		written := r <= unicode.MaxASCII && isVerbatimRune(r)
		if !written {
			return false
		}
	}
	return true
}

func isVerbatimRune(r rune) bool {
	return isWordRune(r) || strings.ContainsRune(" -_.,:;/@=#", r)
}

// tokens splits text into lowercase words the way the splitByNonAlpha tokenizer of the lower(Body)
// index does, for the ASCII text verbatim allows.
func tokens(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !isWordRune(r) })
}

func isWordRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

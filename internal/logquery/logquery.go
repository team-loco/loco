// Package logquery parses the query language: free text, key:value fields, @path:value fields that
// read a path inside a JSON message, AND, OR, - negation and parentheses. Callers compile the
// expressions for their own store and give keys their meaning.
package logquery

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxLength bounds a query in bytes.
	MaxLength = 4096
	maxTerms  = 100
	maxDepth  = 16
)

// Expr is a parsed query: And, Or, Not, Text or Field.
type Expr interface{ expr() }

// And matches when every term matches.
type And struct{ Terms []Expr }

// Or matches when any term matches.
type Or struct{ Terms []Expr }

// Not matches when its term does not.
type Not struct{ Term Expr }

// Text matches a record whose text contains Value. Position is where the text starts, counted in
// characters from 1.
type Text struct {
	Value    string
	Position int
}

// Match is how a Field compares its key's value.
type Match int

const (
	Equal Match = iota
	Prefix
	Greater
	GreaterOrEqual
	Less
	LessOrEqual
	Between
)

// Field matches a record whose Key, or the value at Path in its JSON message, holds Value (Equal,
// Prefix) or a number compared with Low and High. A field written key:value has a Key and no Path;
// one written @path:value has a Path and no Key. Position is where the field starts, counted in
// characters from 1.
type Field struct {
	Key       string
	Path      []Step
	Match     Match
	Value     string
	Low, High float64
	Position  int
}

// Step is one step of a JSON path: the object member Key, or the array element Index, counted from
// 0, when Key is empty.
type Step struct {
	Key   string
	Index int
}

func (And) expr()   {}
func (Or) expr()    {}
func (Not) expr()   {}
func (Text) expr()  {}
func (Field) expr() {}

// Quote writes value as a quoted phrase or field value that matches it exactly.
func Quote(value string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value) + `"`
}

// Uses reports whether expr has a key:value field named key.
func Uses(expr Expr, key string) bool {
	switch expr := expr.(type) {
	case And:
		return slices.ContainsFunc(expr.Terms, func(term Expr) bool { return Uses(term, key) })
	case Or:
		return slices.ContainsFunc(expr.Terms, func(term Expr) bool { return Uses(term, key) })
	case Not:
		return Uses(expr.Term, key)
	case Field:
		return expr.Key == key
	}
	return false
}

// CheckFields returns the first error check reports for a field of expr.
func CheckFields(expr Expr, check func(Field) error) error {
	return CheckTerms(expr, func(term Expr) error {
		if field, ok := term.(Field); ok {
			return check(field)
		}
		return nil
	})
}

// CheckTerms returns the first error check reports for a Text or Field of expr, in query order.
func CheckTerms(expr Expr, check func(Expr) error) error {
	var terms []Expr
	switch expr := expr.(type) {
	case And:
		terms = expr.Terms
	case Or:
		terms = expr.Terms
	case Not:
		terms = []Expr{expr.Term}
	case Text, Field:
		return check(expr)
	}
	for _, term := range terms {
		if err := CheckTerms(term, check); err != nil {
			return err
		}
	}
	return nil
}

// SyntaxError is a query the parser rejects; Position counts characters from 1.
type SyntaxError struct {
	Position int
	Message  string
}

func (e *SyntaxError) Error() string {
	return fmt.Sprintf("%s at position %d", e.Message, e.Position)
}

// Parse parses query, returning nil for an empty one. Cases: testdata/terms.json.
func Parse(query string) (Expr, error) {
	if len(query) > MaxLength {
		return nil, &SyntaxError{Position: 1, Message: fmt.Sprintf("query is longer than %d bytes", MaxLength)}
	}
	if !utf8.ValidString(query) {
		return nil, &SyntaxError{Position: 1, Message: "query is not valid UTF-8"}
	}
	p := &parser{src: []rune(query)}
	p.space()
	if p.end() {
		return nil, nil
	}
	expr, err := p.or()
	if err != nil {
		return nil, err
	}
	if !p.end() {
		return nil, p.errorf("unexpected %q", string(p.peek()))
	}
	return expr, nil
}

type parser struct {
	src   []rune
	pos   int
	terms int
	depth int
}

func (p *parser) or() (Expr, error) {
	first, err := p.and()
	if err != nil {
		return nil, err
	}
	terms := []Expr{first}
	for p.keyword("OR") {
		next, err := p.and()
		if err != nil {
			return nil, err
		}
		terms = append(terms, next)
	}
	if len(terms) == 1 {
		return first, nil
	}
	return Or{Terms: terms}, nil
}

func (p *parser) and() (Expr, error) {
	var terms []Expr
	for {
		if len(terms) > 0 {
			p.keyword("AND")
		}
		term, err := p.unary()
		if err != nil {
			return nil, err
		}
		terms = append(terms, term)
		p.space()
		if p.end() || p.peek() == ')' || p.atKeyword("OR") {
			break
		}
	}
	if len(terms) == 1 {
		return terms[0], nil
	}
	return And{Terms: terms}, nil
}

func (p *parser) unary() (Expr, error) {
	p.space()
	if p.end() || p.peek() == ')' || p.atKeyword("AND") || p.atKeyword("OR") {
		return nil, p.errorf("expected a term")
	}
	if p.peek() != '-' {
		return p.primary()
	}
	p.pos++
	if p.end() || unicode.IsSpace(p.peek()) {
		return nil, p.errorf("expected a term after -")
	}
	if err := p.enter(); err != nil {
		return nil, err
	}
	term, err := p.unary()
	p.depth--
	if err != nil {
		return nil, err
	}
	return Not{Term: term}, nil
}

func (p *parser) primary() (Expr, error) {
	switch p.peek() {
	case '(':
		open := p.pos
		p.pos++
		if err := p.enter(); err != nil {
			return nil, err
		}
		expr, err := p.or()
		p.depth--
		if err != nil {
			return nil, err
		}
		if p.end() || p.peek() != ')' {
			return nil, &SyntaxError{Position: open + 1, Message: "unclosed ("}
		}
		p.pos++
		return expr, nil
	case '@':
		return p.pathField()
	case '"':
		start := p.pos
		phrase, err := p.quoted()
		if err != nil {
			return nil, err
		}
		if phrase == "" {
			return nil, &SyntaxError{Position: start + 1, Message: "empty phrase"}
		}
		return p.term(Text{Value: phrase, Position: start + 1})
	default:
		if colon, ok := p.keyEnd(); ok {
			start := p.pos
			key := string(p.src[start:colon])
			p.pos = colon + 1
			return p.value(Field{Key: key, Position: start + 1}, key)
		}
		start := p.pos
		return p.term(Text{Value: p.word(), Position: start + 1})
	}
}

// keyEnd returns where the colon after the key of a key:value field at the current position
// stands. A key starts with a letter or _ and goes on with letters, digits and _.-/. A word that
// ends at its colon, as in "Error: connection refused" or "(timeout OR Error:)", is text.
func (p *parser) keyEnd() (int, bool) {
	first := p.peek()
	if !unicode.IsLetter(first) && first != '_' {
		return 0, false
	}
	end := p.pos
	for end < len(p.src) && isKeyRune(p.src[end]) {
		end++
	}
	if end == len(p.src) || p.src[end] != ':' {
		return 0, false
	}
	return end, !p.wordEndsAt(end + 1)
}

// wordEndsAt reports whether the query ends, or has a space or a closing parenthesis, at i.
func (p *parser) wordEndsAt(i int) bool {
	return i == len(p.src) || endsWord(p.src[i])
}

func endsWord(r rune) bool {
	return unicode.IsSpace(r) || r == ')'
}

func isKeyRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("_.-/", r)
}

func (p *parser) pathField() (Expr, error) {
	start := p.pos
	p.pos++
	path, err := p.path()
	if err != nil {
		return nil, err
	}
	name := string(p.src[start:p.pos])
	if p.end() || p.peek() != ':' {
		return nil, p.errorf("expected : after %s", name)
	}
	p.pos++
	return p.value(Field{Path: path, Position: start + 1}, name)
}

// value reads the value of field, whose name is written as name, after its colon.
func (p *parser) value(field Field, name string) (Expr, error) {
	var err error
	switch {
	case p.end() || unicode.IsSpace(p.peek()) || p.peek() == ')':
		return nil, p.errorf("expected a value after %s:", name)
	case p.peek() == '"':
		if field.Value, err = p.quoted(); err != nil {
			return nil, err
		}
	case p.peek() == '>' || p.peek() == '<':
		if err := p.comparison(&field); err != nil {
			return nil, err
		}
	default:
		if err := p.bareValue(&field); err != nil {
			return nil, err
		}
	}
	return p.term(field)
}

// path reads a JSON path after @: keys of letters, digits and _-/ joined by dots, each optionally
// followed by [index] steps.
func (p *parser) path() ([]Step, error) {
	var path []Step
	for {
		key := p.run(func(r rune) bool { return r != '.' && isKeyRune(r) })
		if key == "" {
			switch {
			case len(path) > 0:
				return nil, p.errorf("expected a key after .")
			case !p.end() && p.peek() == '[':
				return nil, p.errorf("expected a key before [")
			}
			return nil, p.errorf("expected a key after @")
		}
		path = append(path, Step{Key: key})
		for !p.end() && p.peek() == '[' {
			open := p.pos
			index, ok := p.index()
			if !ok {
				return nil, &SyntaxError{Position: open + 1, Message: "expected [index] with a number"}
			}
			path = append(path, Step{Index: index})
		}
		if p.end() || p.peek() != '.' {
			return path, nil
		}
		p.pos++
	}
}

// index reads an [index] step of at most math.MaxInt32, which ClickHouse reads as a positive
// array position.
func (p *parser) index() (int, bool) {
	p.pos++
	index, err := strconv.Atoi(p.run(func(r rune) bool { return r >= '0' && r <= '9' }))
	inRange := err == nil && index <= math.MaxInt32
	closed := !p.end() && p.peek() == ']'
	if !inRange || !closed {
		return 0, false
	}
	p.pos++
	return index, true
}

func (p *parser) comparison(field *Field) error {
	operator := string(p.peek())
	p.pos++
	if !p.end() && p.peek() == '=' {
		operator += "="
		p.pos++
	}
	field.Match = map[string]Match{">": Greater, ">=": GreaterOrEqual, "<": Less, "<=": LessOrEqual}[operator]
	start := p.pos
	number, err := number(p.bare(), start)
	field.Low, field.High = number, number
	return err
}

func (p *parser) bareValue(field *Field) error {
	start := p.pos
	value := p.bare()
	switch {
	case strings.ContainsRune(value, '"'):
		return &SyntaxError{Position: start + 1, Message: "quote the whole value"}
	case strings.ContainsRune(value, ':'):
		return &SyntaxError{Position: start + 1, Message: "quote values that contain :"}
	case strings.Contains(value, ".."):
		low, high, _ := strings.Cut(value, "..")
		var lowErr, highErr error
		field.Low, lowErr = number(low, start)
		field.High, highErr = number(high, start)
		if lowErr != nil || highErr != nil {
			return &SyntaxError{Position: start + 1, Message: "write a range as 1..9, or quote values that contain .."}
		}
		if field.Low > field.High {
			return &SyntaxError{Position: start + 1, Message: "range starts above its end"}
		}
		field.Match = Between
		return nil
	}
	if star := strings.IndexRune(value, '*'); star >= 0 {
		if star != len(value)-1 || star == 0 {
			return &SyntaxError{
				Position: start + utf8.RuneCountInString(value[:star]) + 1,
				Message:  "* only ends a prefix, as in /api/*",
			}
		}
		field.Match, field.Value = Prefix, value[:star]
		return nil
	}
	field.Value = value
	return nil
}

func number(text string, start int) (float64, error) {
	number, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, &SyntaxError{Position: start + 1, Message: fmt.Sprintf("expected a number, got %q", text)}
	}
	return number, nil
}

// quoted reads a "..." string with \" and \\ escapes.
func (p *parser) quoted() (string, error) {
	open := p.pos
	p.pos++
	var value strings.Builder
	for !p.end() {
		r := p.peek()
		p.pos++
		switch r {
		case '"':
			return value.String(), nil
		case '\\':
			if p.end() || (p.peek() != '"' && p.peek() != '\\') {
				return "", p.errorf(`expected \" or \\ after \`)
			}
			value.WriteRune(p.peek())
			p.pos++
		default:
			value.WriteRune(r)
		}
	}
	return "", &SyntaxError{Position: open + 1, Message: "unclosed quote"}
}

func (p *parser) word() string {
	return p.run(func(r rune) bool { return !unicode.IsSpace(r) && r != '(' && r != ')' && r != '"' })
}

func (p *parser) bare() string {
	return p.run(func(r rune) bool { return !unicode.IsSpace(r) && r != '(' && r != ')' })
}

func (p *parser) run(keep func(rune) bool) string {
	start := p.pos
	for !p.end() && keep(p.peek()) {
		p.pos++
	}
	return string(p.src[start:p.pos])
}

func (p *parser) term(expr Expr) (Expr, error) {
	p.terms++
	if p.terms > maxTerms {
		return nil, p.errorf("query has more than %d terms", maxTerms)
	}
	return expr, nil
}

func (p *parser) enter() error {
	p.depth++
	if p.depth > maxDepth {
		return p.errorf("query nests deeper than %d levels", maxDepth)
	}
	return nil
}

// keyword consumes word when it stands alone at the current position.
func (p *parser) keyword(word string) bool {
	p.space()
	if !p.atKeyword(word) {
		return false
	}
	p.pos += len(word)
	return true
}

func (p *parser) atKeyword(word string) bool {
	end := p.pos + len(word)
	if end > len(p.src) || string(p.src[p.pos:end]) != word {
		return false
	}
	return end == len(p.src) || unicode.IsSpace(p.src[end]) || p.src[end] == '('
}

func (p *parser) space() {
	for !p.end() && unicode.IsSpace(p.peek()) {
		p.pos++
	}
}

func (p *parser) end() bool  { return p.pos >= len(p.src) }
func (p *parser) peek() rune { return p.src[p.pos] }

func (p *parser) errorf(format string, args ...any) *SyntaxError {
	return &SyntaxError{Position: p.pos + 1, Message: fmt.Sprintf(format, args...)}
}

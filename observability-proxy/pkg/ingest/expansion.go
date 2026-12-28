package ingest

import (
	"cmp"
	"errors"
	"maps"
	"slices"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const (
	// recordCost is the memory of a record without its text, with the attributes the proxy adds to it.
	recordCost = 1100
	// elementCost is the memory of any other repeated element, such as an attribute, event or bucket.
	elementCost = 48
	// maxDepth is the deepest nesting of messages, the limit common to protobuf decoders.
	maxDepth = 100
	// The decoder reads a resource's deprecated scopes field as its scopes field.
	deprecatedScopesField = 1000
	scopesField           = 2
)

var (
	errTooDeep = errors.New("message nested too deeply")
	errGroup   = errors.New("message holds a protobuf group")
)

// cost is the memory of a message: own once decoded, expanded once each row copies what its record shares.
type cost struct {
	records  int64
	encoded  int64
	own      int64
	expanded int64
}

func (c *cost) add(other cost) {
	c.records += other.records
	c.encoded += other.encoded
	c.own += other.own
	c.expanded += other.expanded
}

// growth is the memory each encoded byte takes.
func (c *cost) growth() float64 { return float64(c.expanded) / float64(c.encoded) }

// isRecord reports whether each message becomes a row.
func isRecord(message protoreflect.MessageDescriptor) bool {
	switch message.Name() {
	case "LogRecord", "Span", "NumberDataPoint", "HistogramDataPoint", "ExponentialHistogramDataPoint",
		"SummaryDataPoint":
		return true
	}
	return false
}

// isNested reports whether a row holds the message as JSON.
func isNested(message protoreflect.MessageDescriptor) bool {
	return message.Name() == "ArrayValue" || message.Name() == "KeyValueList"
}

// measure walks an encoded message without decoding it. nested is whether a row holds the message as JSON.
func measure(message protoreflect.MessageDescriptor, body []byte, nested bool, depth int) (cost, error) {
	if depth > maxDepth {
		return cost{}, errTooDeep
	}
	nested = nested || isNested(message)
	var rows cost
	// Each row copies what is shared, except what is unstored.
	var shared, unstored int64
	err := eachField(body, func(number protowire.Number, wire protowire.Type, field, value []byte) error {
		if number == deprecatedScopesField {
			number = scopesField
		}
		descriptor := message.Fields().ByNumber(number)
		if descriptor == nil {
			shared += int64(len(field))
			return nil
		}
		if descriptor.Message() == nil || wire != protowire.BytesType {
			shared += textSize(descriptor, field, nested) + elements(descriptor, wire, value)*elementCost
			return nil
		}
		child, err := measure(descriptor.Message(), value, nested, depth+1)
		if err != nil {
			return err
		}
		if descriptor.IsList() {
			child.own += elementCost
			child.expanded += elementCost
		}
		switch {
		case child.records > 0:
			rows.add(child)
		case message.Name() == "ScopeSpans" && descriptor.Name() == "scope":
			stored := scopeText(value)
			shared += stored
			unstored += child.own - stored
		default:
			shared += child.own
		}
		return nil
	})
	if isRecord(message) {
		// The decoded record and its row each hold the text.
		own := recordCost + 2*shared
		return cost{records: 1, own: own, expanded: own}, err
	}
	rows.own += shared + unstored
	rows.expanded += (rows.records+1)*shared + unstored
	return rows, err
}

// scopeText counts a scope's name and version, the only parts of it a span's row holds.
func scopeText(scope []byte) int64 {
	var size int64
	for _, field := range []protowire.Number{1, 2} {
		for _, text := range fieldValues(scope, field) {
			size += int64(len(text))
		}
	}
	return size
}

// textSize is the most bytes a row holds for an encoded field.
func textSize(descriptor protoreflect.FieldDescriptor, field []byte, nested bool) int64 {
	size := int64(len(field))
	if nested {
		size = 0
		for _, b := range field {
			switch {
			case b == '"' || b == '\\':
				size += 2
			case b < ' ' || b >= utf8.RuneSelf:
				size += int64(len(`\u0000`))
			default:
				size++
			}
		}
	}
	if descriptor.Kind() == protoreflect.BytesKind {
		// A row holds bytes as hex or base64.
		return 2 * size
	}
	return size
}

// elements counts the numbers in a repeated field, which are packed into one value or one per field.
func elements(field protoreflect.FieldDescriptor, wire protowire.Type, value []byte) int64 {
	if !field.IsList() {
		return 0
	}
	if wire != protowire.BytesType {
		return 1
	}
	if field.Kind() == protoreflect.DoubleKind || field.Kind() == protoreflect.Fixed64Kind {
		return int64(len(value) / protowire.SizeFixed64())
	}
	var count int64
	for _, b := range value {
		if b < 0x80 {
			count++
		}
	}
	return count
}

// encodedWorkspace is workspaceOf for an encoded resource and its records that measure accepted.
func encodedWorkspace(body []byte) string {
	for _, resource := range fieldValues(body, 1) {
		for _, attribute := range fieldValues(resource, 1) {
			key := fieldValues(attribute, 1)
			if len(key) == 0 || string(key[len(key)-1]) != workspaceAttribute {
				continue
			}
			var workspace string
			for _, value := range fieldValues(attribute, 2) {
				for _, text := range fieldValues(value, 1) {
					workspace = string(text)
				}
			}
			return workspace
		}
	}
	return ""
}

func fieldValues(body []byte, want protowire.Number) [][]byte {
	var values [][]byte
	err := eachField(body, func(number protowire.Number, _ protowire.Type, _, value []byte) error {
		if number == want {
			values = append(values, value)
		}
		return nil
	})
	if err != nil {
		return nil
	}
	return values
}

// eachField calls visit with every field of an encoded message: the whole field and its value.
func eachField(body []byte, visit func(protowire.Number, protowire.Type, []byte, []byte) error) error {
	for len(body) > 0 {
		number, wire, tag := protowire.ConsumeTag(body)
		if tag < 0 {
			return protowire.ParseError(tag)
		}
		if wire == protowire.StartGroupType {
			return errGroup
		}
		size := protowire.ConsumeFieldValue(number, wire, body[tag:])
		if size < 0 {
			return protowire.ParseError(size)
		}
		value := body[tag : tag+size]
		if wire == protowire.BytesType {
			value, _ = protowire.ConsumeBytes(value)
		}
		if err := visit(number, wire, body[:tag+size], value); err != nil {
			return err
		}
		body = body[tag+size:]
	}
	return nil
}

// limitRows drops workspaces from an encoded request until the rest fits in limit bytes, first those that
// grow the most when stored.
func limitRows(
	request protoreflect.MessageDescriptor, body []byte, limit int64,
) (rest []byte, total cost, dropped int64, err error) {
	type entry struct {
		workspace string
		field     []byte
	}
	var entries []entry
	costs := map[string]cost{}
	resources := request.Fields().ByNumber(1).Message()
	err = eachField(body, func(number protowire.Number, _ protowire.Type, field, value []byte) error {
		if number != 1 {
			return nil
		}
		size, measureErr := measure(resources, value, false, 1)
		if measureErr != nil {
			return measureErr
		}
		size.encoded = int64(len(field))
		size.own += elementCost
		size.expanded += elementCost
		workspace := encodedWorkspace(value)
		entries = append(entries, entry{workspace, field})
		size.add(costs[workspace])
		costs[workspace] = size
		return nil
	})
	if err != nil {
		return nil, cost{}, 0, err
	}
	for _, size := range costs {
		total.add(size)
	}
	if total.expanded <= limit {
		return body, total, 0, nil
	}
	received := total.records
	refused := map[string]bool{}
	order := slices.SortedFunc(maps.Keys(costs), func(a, b string) int {
		first, second := costs[a], costs[b]
		return cmp.Or(cmp.Compare(second.growth(), first.growth()),
			cmp.Compare(second.expanded, first.expanded), cmp.Compare(a, b))
	})
	for _, workspace := range order {
		if total.expanded <= limit {
			break
		}
		refused[workspace] = true
		total.records -= costs[workspace].records
		total.own -= costs[workspace].own
		total.expanded -= costs[workspace].expanded
	}
	for _, entry := range entries {
		if !refused[entry.workspace] {
			rest = append(rest, entry.field...)
		}
	}
	return rest, total, received - total.records, nil
}

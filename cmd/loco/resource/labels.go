package resource

import (
	"fmt"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"
)

// parseEnum reads the name of a protobuf enum value without its prefix, such as "service". An empty
// name is the zero value; it rejects names the enum does not define and the zero value's own name.
func parseEnum[T ~int32](name, flag, prefix string, values map[string]int32) (T, error) {
	if name == "" {
		return 0, nil
	}
	value, ok := values[prefix+strings.ToUpper(name)]
	if !ok || value == 0 {
		return 0, fmt.Errorf("invalid --%s %q", flag, name)
	}
	return T(value), nil
}

// knownLabel is enumLabel, or empty for an unspecified value.
func knownLabel(name, prefix string) string {
	if strings.HasSuffix(name, "_UNSPECIFIED") {
		return ""
	}
	return enumLabel(name, prefix)
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// rfc3339 formats a timestamp in UTC, or returns "" for an unset one.
func rfc3339(ts *timestamppb.Timestamp) string {
	if ts == nil {
		return ""
	}
	return ts.AsTime().UTC().Format(time.RFC3339)
}

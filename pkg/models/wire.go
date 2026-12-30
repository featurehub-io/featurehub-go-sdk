package models

import (
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"slices"
	"strings"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/strategies"
)

// WireValue is how an attribute value is written when it is sent (as a query parameter or in the x-featurehub
// header), as every FeatureHub SDK writes it: a time in UTC ISO-8601 to the second, a number as JavaScript's String(n) does
// (a whole number without a fraction, NaN, Infinity), a boolean as "true" or "false", and a string as it is.
func WireValue(value any) string {
	return strategies.JSToString(value)
}

// WireValues is a value as the strings sent for it: one per element of a list (nil elements left out), or just
// the one. nil, and an empty list, have none.
func WireValues(value any) []string {
	if value == nil {
		return nil
	}
	if list, ok := asList(value); ok {
		values := make([]string, 0, len(list))
		for _, element := range list {
			if element != nil {
				values = append(values, WireValue(element))
			}
		}
		return values
	}
	return []string{WireValue(value)}
}

// AsList returns the elements of a slice or array (other than a []byte), and whether value is one.
func AsList(value any) ([]any, bool) { return asList(value) }

// asList returns the elements of a slice or array (other than a []byte), and whether value is one:
func asList(value any) ([]any, bool) {
	switch v := value.(type) {
	case []any:
		return v, true
	case []string:
		list := make([]any, len(v))
		for i, s := range v {
			list[i] = s
		}
		return list, true
	case nil, string, []byte:
		return nil, false
	}
	rv := reflect.ValueOf(value)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil, false
	}
	list := make([]any, rv.Len())
	for i := range list {
		list[i] = rv.Index(i).Interface()
	}
	return list, true
}

// HeaderFromAttributes is the canonical x-featurehub header for attributes (name to the strings sent for it), as
// every FeatureHub SDK builds it (the protocol's encoding.evaluation_context.x_featurehub_header): for each
// attribute with at least one value, EncodeURIComponent(name) + "=" + EncodeURIComponent(its values joined by
// ","); the encoded strings sorted by byte (ordinal) comparison and joined by ",". This is not form encoding: a
// space is %20. No attributes is no header (""). Its SHA-256 is the contextSha (see
// ContextSHA), which a cache in front of FeatureHub keys on, so it must be exactly the same in every SDK.
func HeaderFromAttributes(attributes map[string][]string) string {
	parts := make([]string, 0, len(attributes))
	for name, values := range attributes {
		if len(values) == 0 {
			continue
		}
		parts = append(parts, EncodeURIComponent(name)+"="+EncodeURIComponent(strings.Join(values, ",")))
	}
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

// ContextSHA is the contextSha query parameter for an x-featurehub header (the protocol's
// encoding.evaluation_context.context_sha): its SHA-256 as 64 lowercase hex characters, or "0" for no header (an
// empty one included).
func ContextSHA(header string) string {
	if header == "" {
		return "0"
	}
	sum := sha256.Sum256([]byte(header))
	return hex.EncodeToString(sum[:])
}

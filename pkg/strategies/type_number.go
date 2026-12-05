package strategies

import (
	"encoding/json"
	"math"
	"regexp"
	"strconv"
)

// TypeNumber is for numerical values:
const TypeNumber = "NUMBER"

// strictNumberPattern is the only form a string may take to be a number (the protocol's
// js_conversions.strict_number): an optional sign, digits, and optionally a fraction. Nothing before or after it,
// not even whitespace; no exponents, hex, "Infinity" or leading or trailing ".".
var strictNumberPattern = regexp.MustCompile(`^[+-]?[0-9]+(\.[0-9]+)?$`)

// StrictNumber converts a context or strategy value to a number, as the protocol's strict_number does: a finite
// Go number (any int, uint or float type, or a json.Number in the strict form), or a string that is exactly a
// decimal integer or float. Anything else (a string such as "12abc", "1e3", " 3" or "", a boolean, a time, NaN or an
// infinity) is not a number.
func StrictNumber(value interface{}) (float64, bool) {
	var f float64
	switch v := value.(type) {
	case int:
		f = float64(v)
	case int8:
		f = float64(v)
	case int16:
		f = float64(v)
	case int32:
		f = float64(v)
	case int64:
		f = float64(v)
	case uint:
		f = float64(v)
	case uint8:
		f = float64(v)
	case uint16:
		f = float64(v)
	case uint32:
		f = float64(v)
	case uint64:
		f = float64(v)
	case float32:
		f = float64(v)
	case float64:
		f = v
	case json.Number:
		return StrictNumber(string(v))
	case string:
		if !strictNumberPattern.MatchString(v) {
			return 0, false
		}
		parsed, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return 0, false
		}
		f = parsed
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// Number matches a NUMBER attribute (rollout-strategies.yaml matchers.NUMBER, with strict_number). A supplied value
// that is not a number never matches, whatever the conditional (NOT_EQUALS and EXCLUDES included); option values
// that are not numbers are ignored, as nil ones are (so NOT_EQUALS and EXCLUDES with no number values are true).
// EQUALS, NOT_EQUALS, GREATER, GREATER_EQUALS, LESS and LESS_EQUALS compare numerically, ANY option satisfying it
// (NOT_EQUALS: none equal). INCLUDES, EXCLUDES, STARTS_WITH, ENDS_WITH and REGEX are STRING's, on the supplied
// number as JSToString writes it ("100.0" is "100") and the number options as they are written. It never returns an
// error.
func Number(conditional string, options []interface{}, value interface{}) (bool, error) {
	supplied, ok := StrictNumber(value)
	if !ok {
		return false, nil
	}

	numbers := make([]float64, 0, len(options))
	texts := make([]string, 0, len(options))
	for _, option := range options {
		if number, ok := StrictNumber(option); ok {
			numbers = append(numbers, number)
			texts = append(texts, JSToString(option))
		}
	}

	switch conditional {
	case ConditionalEquals:
		return anyOf(numbers, func(n float64) bool { return supplied == n }), nil
	case ConditionalNotEquals:
		return !anyOf(numbers, func(n float64) bool { return supplied == n }), nil
	case ConditionalGreater:
		return anyOf(numbers, func(n float64) bool { return supplied > n }), nil
	case ConditionalGreaterEquals:
		return anyOf(numbers, func(n float64) bool { return supplied >= n }), nil
	case ConditionalLess:
		return anyOf(numbers, func(n float64) bool { return supplied < n }), nil
	case ConditionalLessEquals:
		return anyOf(numbers, func(n float64) bool { return supplied <= n }), nil
	}
	return matchString(conditional, texts, JSToString(supplied)), nil
}

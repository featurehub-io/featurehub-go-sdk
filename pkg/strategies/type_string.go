package strategies

import "strings"

// TypeString is for string values (eg "something"):
const TypeString = "STRING"

// String matches a STRING attribute (rollout-strategies.yaml matchers.STRING): the supplied value and the options
// (nil ones dropped) as JSToString writes them. Every conditional but NOT_EQUALS and EXCLUDES is true if ANY option
// satisfies it; those two are true if none does (so with no options). It never returns an error.
func String(conditional string, options []interface{}, value interface{}) (bool, error) {
	return matchString(conditional, stringValues(options), JSToString(value)), nil
}

// matchString applies conditional to the supplied string and the option strings, as STRING does (DATE, DATETIME
// and NUMBER's string conditionals use it too):
func matchString(conditional string, options []string, supplied string) bool {
	switch conditional {
	case ConditionalEquals:
		return anyOf(options, func(o string) bool { return supplied == o })
	case ConditionalNotEquals:
		return !anyOf(options, func(o string) bool { return supplied == o })
	case ConditionalEndsWith:
		return anyOf(options, func(o string) bool { return strings.HasSuffix(supplied, o) })
	case ConditionalStartsWith:
		return anyOf(options, func(o string) bool { return strings.HasPrefix(supplied, o) })
	case ConditionalGreater:
		return anyOf(options, func(o string) bool { return compareStrings(supplied, o) > 0 })
	case ConditionalGreaterEquals:
		return anyOf(options, func(o string) bool { return compareStrings(supplied, o) >= 0 })
	case ConditionalLess:
		return anyOf(options, func(o string) bool { return compareStrings(supplied, o) < 0 })
	case ConditionalLessEquals:
		return anyOf(options, func(o string) bool { return compareStrings(supplied, o) <= 0 })
	case ConditionalIncludes:
		return anyOf(options, func(o string) bool { return strings.Contains(supplied, o) })
	case ConditionalExcludes:
		return !anyOf(options, func(o string) bool { return strings.Contains(supplied, o) })
	case ConditionalRegex:
		return anyOf(options, func(o string) bool { return regexMatch(supplied, o) })
	}
	return false
}

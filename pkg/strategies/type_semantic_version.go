package strategies

import (
	"math"
	"strings"
)

// TypeSemanticVersion is for semver values (eg 2.1.3):
const TypeSemanticVersion = "SEMANTIC_VERSION"

// semverCompare compares two versions as the semver-compare npm package (1.0.0) does
// (rollout-strategies.yaml matchers.SEMANTIC_VERSION.compare): 1, -1 or 0. The first three "."-separated parts
// are compared as JavaScript numbers (a missing part is NaN); a number beats NaN, and two NaNs are equal.
// Pre-release and build suffixes are not understood ("1.2.3-beta" has a NaN third part).
func semverCompare(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < 3; i++ {
		na, nb := math.NaN(), math.NaN()
		if i < len(pa) {
			na = jsNumber(pa[i])
		}
		if i < len(pb) {
			nb = jsNumber(pb[i])
		}
		switch {
		case na > nb:
			return 1
		case nb > na:
			return -1
		case !math.IsNaN(na) && math.IsNaN(nb):
			return 1
		case math.IsNaN(na) && !math.IsNaN(nb):
			return -1
		}
	}
	return 0
}

// SemanticVersion matches a SEMANTIC_VERSION attribute (rollout-strategies.yaml matchers.SEMANTIC_VERSION): the
// supplied value and the options (nil ones dropped) as JSToString writes them, compared with semverCompare.
// EQUALS and INCLUDES: any option compares equal; NOT_EQUALS and EXCLUDES: any option compares unequal (ANY, not
// none); GREATER, GREATER_EQUALS, LESS and LESS_EQUALS: the supplied version compares so with any option.
// STARTS_WITH, ENDS_WITH and REGEX never match. It never returns an error.
func SemanticVersion(conditional string, options []interface{}, value interface{}) (bool, error) {
	supplied := JSToString(value)
	compare := func(test func(int) bool) bool {
		return anyOf(stringValues(options), func(o string) bool { return test(semverCompare(supplied, o)) })
	}
	switch conditional {
	case ConditionalEquals, ConditionalIncludes:
		return compare(func(c int) bool { return c == 0 }), nil
	case ConditionalNotEquals, ConditionalExcludes:
		return compare(func(c int) bool { return c != 0 }), nil
	case ConditionalGreater:
		return compare(func(c int) bool { return c > 0 }), nil
	case ConditionalGreaterEquals:
		return compare(func(c int) bool { return c >= 0 }), nil
	case ConditionalLess:
		return compare(func(c int) bool { return c < 0 }), nil
	case ConditionalLessEquals:
		return compare(func(c int) bool { return c <= 0 }), nil
	}
	return false, nil
}

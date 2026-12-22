package strategies

// TypeSemanticVersion is for semver values (eg 2.1.3):
const TypeSemanticVersion = "SEMANTIC_VERSION"

// SemanticVersion matches a SEMANTIC_VERSION attribute (rollout-strategies.yaml matchers.SEMANTIC_VERSION). The
// supplied value is a SemVer 2.0.0 version (parseSemver: an optional leading "v", a missing minor or patch is 0),
// ordered by SemVer precedence, so 1.2.3-beta is lower than 1.2.3; one that is not a version never matches.
// EQUALS, GREATER, GREATER_EQUALS, LESS and LESS_EQUALS compare it with each option that is a version, ANY option
// satisfying it; NOT_EQUALS: none is equal. INCLUDES and EXCLUDES: it satisfies any, or none, of the options as
// node-semver ranges (^1.2, >=1.0.0 <2.0.0, 1.x || >=3.0.0). Options that are not versions (or ranges) are ignored,
// as nil ones are. STARTS_WITH, ENDS_WITH and REGEX never match. It never returns an error.
func SemanticVersion(conditional string, options []interface{}, value interface{}) (bool, error) {
	supplied, ok := parseSemver(JSToString(value))
	if !ok {
		return false, nil
	}
	compare := func(test func(int) bool) bool {
		return anyOf(stringValues(options), func(option string) bool {
			version, ok := parseSemver(option)
			return ok && test(supplied.compare(version))
		})
	}
	inRange := func() bool {
		return anyOf(stringValues(options), func(option string) bool {
			r, ok := cachedSemverRange(option)
			return ok && r.contains(supplied)
		})
	}
	switch conditional {
	case ConditionalEquals:
		return compare(func(c int) bool { return c == 0 }), nil
	case ConditionalNotEquals:
		return !compare(func(c int) bool { return c == 0 }), nil
	case ConditionalGreater:
		return compare(func(c int) bool { return c > 0 }), nil
	case ConditionalGreaterEquals:
		return compare(func(c int) bool { return c >= 0 }), nil
	case ConditionalLess:
		return compare(func(c int) bool { return c < 0 }), nil
	case ConditionalLessEquals:
		return compare(func(c int) bool { return c <= 0 }), nil
	case ConditionalIncludes:
		return inRange(), nil
	case ConditionalExcludes:
		return !inRange(), nil
	}
	return false, nil
}

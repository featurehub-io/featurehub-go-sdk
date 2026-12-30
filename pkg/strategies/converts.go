package strategies

// Converts reports whether value, one element of what the context supplies, is a value of the attribute's type
// (rollout-strategies.yaml algorithm.attributes_match): a NUMBER, SEMANTIC_VERSION, DATE, DATETIME, BOOLEAN or IPv4
// IP_ADDRESS. One that isn't never matches, and is dropped as if the context had not supplied it, which matters to
// NOT_EQUALS and EXCLUDES, as they need every element to match. Every value is a STRING.
func Converts(attributeType string, value interface{}) bool {
	ok := true
	switch attributeType {
	case TypeNumber:
		_, ok = StrictNumber(value)
	case TypeSemanticVersion:
		_, ok = parseSemver(JSToString(value))
	case TypeDate, TypeDateTime:
		_, ok = ParseISODateTime(value)
	case TypeBoolean:
		_, ok = toBool(value)
	case TypeIPAddress:
		_, _, err := parseSuppliedIP(JSToString(value))
		ok = err == nil
	}
	return ok
}

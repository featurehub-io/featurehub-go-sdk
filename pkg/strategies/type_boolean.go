package strategies

// TypeBoolean is for true/false values:
const TypeBoolean = "BOOLEAN"

// toBool is a value as a BOOLEAN attribute reads it: a bool as it is, anything else true only if JSToString writes
// it as exactly "true" (so "TRUE", "1" and "yes" are false).
func toBool(value interface{}) bool {
	if b, ok := value.(bool); ok {
		return b
	}
	return JSToString(value) == "true"
}

// Boolean matches a BOOLEAN attribute (rollout-strategies.yaml matchers.BOOLEAN): EQUALS and NOT_EQUALS compare the
// supplied value with the FIRST option (nil ones dropped; the rest are ignored), both read by toBool. No options,
// or any other conditional, never matches. It never returns an error.
func Boolean(conditional string, options []interface{}, value interface{}) (bool, error) {
	var first interface{}
	for _, option := range options {
		if option != nil {
			first = option
			break
		}
	}
	if first == nil {
		return false, nil
	}
	switch conditional {
	case ConditionalEquals:
		return toBool(value) == toBool(first), nil
	case ConditionalNotEquals:
		return toBool(value) != toBool(first), nil
	}
	return false, nil
}

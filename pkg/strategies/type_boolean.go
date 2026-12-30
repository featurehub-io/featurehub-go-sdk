package strategies

import "strings"

// TypeBoolean is for true/false values:
const TypeBoolean = "BOOLEAN"

// toBool is a value as a BOOLEAN attribute reads it, and whether it is a boolean: a bool, or the string "true" or
// "false" in any case. Anything else ("yes", "1", " true", a number) is not one.
func toBool(value interface{}) (result, ok bool) {
	switch v := value.(type) {
	case bool:
		return v, true
	case string:
		switch strings.ToLower(v) {
		case "true":
			return true, true
		case "false":
			return false, true
		}
	}
	return false, false
}

// Boolean matches a BOOLEAN attribute (rollout-strategies.yaml matchers.BOOLEAN): EQUALS and NOT_EQUALS compare the
// supplied value with the FIRST option that is a boolean (the rest are ignored), both read by toBool. A supplied
// value that is not a boolean, no boolean options, or any other conditional, never matches (NOT_EQUALS included).
// It never returns an error.
func Boolean(conditional string, options []interface{}, value interface{}) (bool, error) {
	supplied, ok := toBool(value)
	if !ok {
		return false, nil
	}
	for _, option := range options {
		first, ok := toBool(option)
		if !ok {
			continue
		}
		switch conditional {
		case ConditionalEquals:
			return supplied == first, nil
		case ConditionalNotEquals:
			return supplied != first, nil
		}
		return false, nil
	}
	return false, nil
}

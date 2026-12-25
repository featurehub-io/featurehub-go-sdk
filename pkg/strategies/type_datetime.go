package strategies

import "time"

// TypeDateTime is for DATETIME values (eg "YYYY-MM-DDTHH:MM:SSZ"):
const TypeDateTime = "DATETIME"

// DateTime matches a DATETIME attribute (rollout-strategies.yaml matchers.DATETIME): the supplied value, a
// time.Time or an ISO-8601 date or date-time string (no offset meaning UTC), is compared to the second as
// YYYY-MM-DDTHH:MM:SSZ with the options as STRING compares them: each normalised the same way when it is a
// date-time, and as JSToString writes it otherwise. A supplied value that is not a date-time never matches. It
// never returns an error.
func DateTime(conditional string, options []interface{}, value interface{}) (bool, error) {
	supplied, ok := ParseISODateTime(value)
	if !ok {
		return false, nil
	}
	values := make([]string, 0, len(options))
	for _, option := range options {
		if t, isTime := ParseISODateTime(option); isTime {
			values = append(values, isoSeconds(t))
		} else if option != nil {
			values = append(values, JSToString(option))
		}
	}
	return matchString(conditional, values, isoSeconds(supplied)), nil
}

// NowFor is the value a DATE or DATETIME attribute uses when the context does not supply one: today's UTC date, or
// the time now to the second (rollout-strategies.yaml algorithm.attributes_match).
func NowFor(attributeType string, now time.Time) string {
	if attributeType == TypeDate {
		return isoDate(now)
	}
	return isoSeconds(now)
}

package strategies

import "time"

// TypeDate is for date values (eg "YYYY-MM-DD"):
const TypeDate = "DATE"

// Date matches a DATE attribute (rollout-strategies.yaml matchers.DATE): the supplied value, a time.Time or an
// ISO-8601 date or date-time string (no offset meaning UTC), is compared as its UTC date, YYYY-MM-DD, with the
// options as STRING compares them (so GREATER is lexicographic on ISO dates): each as JSToString writes it, not
// normalised, or a time.Time option as its UTC date. A supplied value that is not a date-time never matches. It
// never returns an error.
func Date(conditional string, options []interface{}, value interface{}) (bool, error) {
	supplied, ok := ParseISODateTime(value)
	if !ok {
		return false, nil
	}
	values := make([]string, 0, len(options))
	for _, option := range options {
		if t, isTime := option.(time.Time); isTime {
			values = append(values, isoDate(t))
		} else if option != nil {
			values = append(values, JSToString(option))
		}
	}
	return matchString(conditional, values, isoDate(supplied)), nil
}

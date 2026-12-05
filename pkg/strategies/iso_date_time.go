package strategies

import (
	"regexp"
	"strings"
	"time"
)

// isoDateTimePattern is the only form a string may take to be a date or date-time (rollout-strategies.yaml
// matchers.iso_date_time), matched case-insensitively after trimming. It is deliberately not a lenient parser:
// "2020-06-15 10:00:00Z" (a space) or "15/06/2020" is not a date-time.
var isoDateTimePattern = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})(T(\d{2}):(\d{2})(:(\d{2})(\.\d+)?)?(Z|[+-]\d{2}:?\d{2})?)?$`)

// ParseISODateTime reads a date-time as every FeatureHub SDK does: a time.Time is its instant, and a string
// matching the ISO-8601 pattern is a date (midnight UTC) or a date-time, converted to UTC; one without an offset
// is UTC, never local time. Anything else (a number, any other string) is not a date-time.
func ParseISODateTime(value interface{}) (time.Time, bool) {
	switch v := value.(type) {
	case time.Time:
		return v.UTC(), true
	case string:
		text := strings.ToUpper(strings.TrimSpace(v))
		parts := isoDateTimePattern.FindStringSubmatch(text)
		if parts == nil {
			return time.Time{}, false
		}
		layout := "2006-01-02"
		if parts[4] != "" {
			layout += "T15:04"
			if parts[7] != "" {
				layout += ":05"
				if parts[9] != "" {
					layout += ".999999999"
				}
			}
			switch zone := parts[10]; {
			case zone == "Z":
				layout += "Z07:00"
			case len(zone) == 6:
				layout += "-07:00"
			case len(zone) == 5:
				layout += "-0700"
			}
		}
		parsed, err := time.ParseInLocation(layout, text, time.UTC)
		if err != nil {
			return time.Time{}, false
		}
		return parsed.UTC(), true
	}
	return time.Time{}, false
}

// isoDate is a date-time's UTC date (YYYY-MM-DD), and isoSeconds it to the second (YYYY-MM-DDTHH:MM:SSZ):
func isoDate(t time.Time) string { return t.UTC().Format("2006-01-02") }
func isoSeconds(t time.Time) string {
	return t.UTC().Truncate(time.Second).Format("2006-01-02T15:04:05Z")
}

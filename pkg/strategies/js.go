package strategies

import (
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/dlclark/regexp2"
)

// JSToString is a value as a string, as JavaScript's String(value) writes it (rollout-strategies.yaml
// js_conversions.js_to_string), and as every FeatureHub SDK sends it: a number without a fraction when it is whole
// (1.0 is "1"), NaN, Infinity and -Infinity, a boolean as "true" or "false", a time in UTC ISO-8601 to the second
// (YYYY-MM-DDTHH:MM:SSZ), and a string as it is.
func JSToString(value interface{}) string {
	switch v := value.(type) {
	case string:
		return v
	case bool:
		return strconv.FormatBool(v)
	case time.Time:
		return isoSeconds(v)
	case float64:
		return jsNumberString(v)
	case float32:
		return jsNumberString(float64(v))
	case int:
		return strconv.Itoa(v)
	case int8, int16, int32, int64:
		return strconv.FormatInt(reflect.ValueOf(v).Int(), 10)
	case uint, uint8, uint16, uint32, uint64:
		return strconv.FormatUint(reflect.ValueOf(v).Uint(), 10)
	case fmt.Stringer:
		return v.String()
	}
	return fmt.Sprint(value)
}

// jsNumberString formats a number as JavaScript's String(n) does:
func jsNumberString(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case f == 0:
		return "0"
	}
	abs := math.Abs(f)
	if abs >= 1e21 || abs < 1e-6 {
		// JavaScript writes the exponent without padding: 1e+21, 1e-7
		s := strconv.FormatFloat(f, 'e', -1, 64)
		mantissa, exponent, _ := strings.Cut(s, "e")
		sign := exponent[:1]
		digits := strings.TrimLeft(exponent[1:], "0")
		return mantissa + "e" + sign + digits
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

var (
	jsDecimalPattern = regexp.MustCompile(`^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$`)
	jsHexPattern     = regexp.MustCompile(`^0[xX]([0-9a-fA-F]+)$`)
	jsBinaryPattern  = regexp.MustCompile(`^0[bB]([01]+)$`)
	jsOctalPattern   = regexp.MustCompile(`^0[oO]([0-7]+)$`)
)

// jsNumber is JavaScript's Number(s) (js_conversions.js_number), used only to compare the parts of semantic
// versions: the whole trimmed string must be numeric (0x, 0b and 0o prefixes included), an empty string is 0, and
// anything else is NaN.
func jsNumber(s string) float64 {
	t := strings.TrimSpace(s)
	switch t {
	case "":
		return 0
	case "Infinity", "+Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	for base, pattern := range map[int]*regexp.Regexp{16: jsHexPattern, 2: jsBinaryPattern, 8: jsOctalPattern} {
		if parts := pattern.FindStringSubmatch(t); parts != nil {
			n, err := strconv.ParseUint(parts[1], base, 64)
			if err != nil {
				return math.Inf(1)
			}
			return float64(n)
		}
	}
	if !jsDecimalPattern.MatchString(t) {
		return math.NaN()
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil && !math.IsInf(f, 0) {
		return math.NaN()
	}
	return f
}

// compareStrings orders strings by UTF-16 code unit, as JavaScript does (js_conversions.string_compare): -1, 0 or
// 1. It differs from Go's byte order only for characters above U+FFFF against those from U+E000 to U+FFFF.
func compareStrings(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	for i := 0; i < len(ra) && i < len(rb); i++ {
		if ra[i] == rb[i] {
			continue
		}
		ua, ub := utf16.Encode(ra[i:i+1]), utf16.Encode(rb[i:i+1])
		for j := 0; j < len(ua) && j < len(ub); j++ {
			if ua[j] != ub[j] {
				if ua[j] < ub[j] {
					return -1
				}
				return 1
			}
		}
		if len(ua) < len(ub) {
			return -1
		}
		return 1
	}
	switch {
	case len(ra) < len(rb):
		return -1
	case len(ra) > len(rb):
		return 1
	}
	return 0
}

// patterns caches compiled REGEX values (nil for one that doesn't compile). Strategies hold few patterns, and a
// sync.Map is read without a lock once a pattern is stored, so evaluations never wait on each other.
var patterns sync.Map

// regexTimeout bounds one match, so a pattern that backtracks badly can't stall an evaluation (it then doesn't
// match):
const regexTimeout = 100 * time.Millisecond

// regexMatch reports whether pattern is found in value (js_conversions.regex): an ECMAScript regular expression
// (regexp2 in ECMAScript mode: lookahead, lookbehind, \b and \d as in JavaScript), searched, not anchored unless
// the pattern anchors. An invalid pattern, or a match that runs out of time, never matches.
func regexMatch(value, pattern string) bool {
	compiled, ok := patterns.Load(pattern)
	if !ok {
		re, err := regexp2.Compile(pattern, regexp2.ECMAScript)
		if err != nil {
			re = nil
		} else {
			re.MatchTimeout = regexTimeout
		}
		compiled, _ = patterns.LoadOrStore(pattern, re)
	}
	re := compiled.(*regexp2.Regexp)
	if re == nil {
		return false
	}
	matched, err := re.MatchString(value)
	return err == nil && matched
}

// stringValues is each non-nil option (an attribute value) as JSToString writes it:
func stringValues(options []interface{}) []string {
	values := make([]string, 0, len(options))
	for _, option := range options {
		if option != nil {
			values = append(values, JSToString(option))
		}
	}
	return values
}

// anyOf reports whether any value satisfies test:
func anyOf[T any](values []T, test func(T) bool) bool {
	for _, v := range values {
		if test(v) {
			return true
		}
	}
	return false
}

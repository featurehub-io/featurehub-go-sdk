package strategies

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// rollout-strategies.yaml matchers.invalid_date_vectors:
func TestDatesMustBeReal(t *testing.T) {
	for _, text := range []string{
		"2020-13-45", "2020-00-10", "2020-02-30", "2021-02-29", "2020-04-31", "2020-02-30T10:00:00Z", "2021-05-05T24:00:00Z",
		"2021-05-05T10:60:00Z", "2021-05-05T23:59:60Z", "2021-05-05T10:00:00+24:00", "2021-05-05T10:00:00+05:75",
		"2021-05-05T10:00:00+99:99", "2021-05-05T10:00:00-2400",
	} {
		_, ok := ParseISODateTime(text)
		assert.False(t, ok, text)
		for _, matcher := range []func(string, []interface{}, interface{}) (bool, error){Date, DateTime} {
			matched, err := matcher(ConditionalNotEquals, []interface{}{"2026-05-27"}, text)
			assert.NoError(t, err)
			assert.False(t, matched, text)
		}
	}
	for _, text := range []string{"2020-02-29", "2021-05-05T23:59:59Z", "2021-05-05T10:00:00+23:59"} {
		_, ok := ParseISODateTime(text)
		assert.True(t, ok, text)
	}
}

// rollout-strategies.yaml matchers.regex_vectors, and other patterns regexp2's ECMAScript mode reads differently from
// JavaScript (each result is Node's):
func TestRegexIsJavaScripts(t *testing.T) {
	for _, c := range []struct {
		pattern, supplied string
		result            bool
	}{
		{`^[\w-\.]+$`, "kwong-pastry.co", true},
		{`^[\w-.]+$`, "kwong-pastry.co", true},
		{`^a\_b$`, "a_b", true},
		{`^a[^]b$`, "a\nb", true},
		{`^\s$`, "\u00a0", true},

		{`^\s$`, "\ufeff", true},
		{`^\s$`, "\u0085", false},
		{`^\S$`, "\u0085", true},
		{`^a++$`, "aa", false},
		{`^a{2}+$`, "aa", false},
		{`(?i)ling`, "LING", false},
		{`[]`, "a", false},
		{`^[^\S\n]$`, " ", true},
		{`^[^\S\n]$`, "\n", false},
		{`^\Z$`, "Z", true},
		{`^\a$`, "a", true},
		{`^\h$`, "h", true},
		{`^[\d-a-c]$`, "-", true},
		{`^[\d-a-c]$`, "b", false},
		{`^.$`, "\r", false},
		{`^\w$`, "\u00e9", false},
		{`é\b`, "\u00e9", false},
		{`^[a&&b]$`, "&", true},
		{`^a{,2}$`, "a{,2}", true},
		{`^.$`, "\u2028", false},        // . is no line terminator
		{`\borm`, "หลิงorm", true},      // a word is ASCII
		{`ง\B`, "หลิง", true},           //
		{`^\a\e\z\A\G$`, "aezAG", true}, // not escapes in JavaScript, so the letters
		{`^\p{L}$`, "p{L}", true},
		{`^\k$`, "k", true},
		{`^(?<n>o)\k<n>$`, "oo", true},
		{`^[a-c-[b]]$`, "b]", true}, // no class subtraction
		{`^[\b]$`, "\b", true},
		{`(?#uni)a`, "a", false}, // not groups in JavaScript, so invalid
		{`(?x)a b`, "ab", false},
		{`(?>a)b`, "ab", false},
		{`(?i)A`, "a", false},
		{`^(?i:A)$`, "a", true},
		{`(?<=ling)orm`, "lingorm", true},
		{`a\b*`, "a", false}, // nothing to repeat
		{`^*a`, "a", false},
		{`a(?<=a)?`, "a", false},
		{`a(?=b)?`, "a", true},
		{`\`, `\`, false},
	} {
		result, err := String(ConditionalRegex, []interface{}{c.pattern}, c.supplied)
		assert.NoError(t, err)
		assert.Equal(t, c.result, result, "%s against %q", c.pattern, c.supplied)
	}
}

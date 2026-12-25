package strategies

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The vectors of rollout-strategies.yaml 2.1.5, except its three for emoji, where this SDK differs (a "." is a whole one, see
// translateRegex), as the specification allows:
func TestRegexVectors(t *testing.T) {
	for _, v := range []struct {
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
		{`^.$`, "\u2028", false},
		{`^\w$`, "\u00e9", false},
		{"\u00e9\\b", "\u00e9", false},
		{`^[a&&b]$`, "&", true},
		{`^a{,2}$`, "a{,2}", true},
		{`a(?<=a)?`, "a", false},
		{`a(?=b)?`, "a", true},
		{`^\p{L}$`, "p{L}", true},
		{`^\p{L}$`, "o", false},
		{`^\pL$`, "pL", true},
		{`^\p{2}$`, "pp", true},
		{`^[\p{L}]$`, "L", true},
		{`^[\p{L}]$`, "o", false},
		{`^\P{L}$`, "P{L}", true},
		{`^\P{L}$`, "1", false},
		{`^\k$`, "k", true},
		{`^\k<a>$`, "k<a>", true},
		{`^(?<a>x)\k<a>$`, "xx", true},
		{`^\x$`, "x", true},
		{`^\x4$`, "x4", true},
		{`^\x41$`, "A", true},
		{`^\u$`, "u", true},
		{`^\u12$`, "u12", true},
		{`^\u{2}$`, "uu", true},
		{`^[\u{2}]$`, "2", true},
		{`^\\u{2}$`, "\\uu", true},
		{`^\u0041$`, "A", true},
	} {
		matched, err := String(ConditionalRegex, []interface{}{v.pattern}, v.supplied)
		assert.NoError(t, err)
		assert.Equal(t, v.result, matched, "%s against %q", v.pattern, v.supplied)
	}
}

// Strings are compared as they are, without normalising them: an e and its accent are not an é.
func TestUnicodeVectors(t *testing.T) {
	for _, v := range []struct {
		conditional, value, supplied string
		result                       bool
	}{
		{"EQUALS", "\u00e9", "e\u0301", false},
		{"NOT_EQUALS", "\u00e9", "e\u0301", true},
		{"ENDS_WITH", "\u00e9", "cafe\u0301", false},
		{"STARTS_WITH", "e", "e\u0301", true},
		{"INCLUDES", "\u0301", "e\u0301", true},
	} {
		matched, err := String(v.conditional, []interface{}{v.value}, v.supplied)
		assert.NoError(t, err)
		assert.Equal(t, v.result, matched, "%s %q against %q", v.conditional, v.value, v.supplied)
	}
}

// The range vectors rollout-strategies.yaml 2.1.5 added, and the other ways of writing any version:
func TestAnyVersionAndBuildMetadataInRanges(t *testing.T) {
	for _, v := range []struct {
		rangeText, supplied string
		result              bool
	}{
		{"^1.2+build", "1.3.0", true},
		{"^1.2+build", "2.0.0", false},
		{"~1.2+build", "1.3.0", false},
		{"1+build", "1.3.0", true},
		{"* || >=1.2.3-beta", "1.2.3-beta", false},
		{"* || >=1.2.3-beta", "1.2.3", true},
		{"x || >=1.2.3-beta", "1.2.3-beta", false},
		{"|| >=1.2.3-beta", "1.2.3-beta", false},
		{">=1.2.3-beta ||", "1.2.3-beta", false},
		{">=0.0.0 || >=1.2.3-beta", "1.2.3-beta", false},
		{">=1.2.3-beta || ^3.0.0", "1.2.3-beta", true},
	} {
		result, err := SemanticVersion(ConditionalIncludes, []interface{}{v.rangeText}, v.supplied)
		assert.NoError(t, err)
		assert.Equal(t, v.result, result, "%s in %q", v.supplied, v.rangeText)
	}
}

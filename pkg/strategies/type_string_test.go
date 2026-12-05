package strategies

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// rollout-strategies.yaml matchers.STRING: ANY value, except NOT_EQUALS and EXCLUDES (none).
func TestString(t *testing.T) {
	shops := []interface{}{"kwong pastry", "omu&co"}
	for _, c := range []struct {
		conditional string
		options     []interface{}
		value       interface{}
		result      bool
	}{
		{ConditionalEquals, shops, "omu&co", true},
		{ConditionalEquals, shops, "chago", false},
		{ConditionalNotEquals, shops, "omu&co", false},
		{ConditionalNotEquals, shops, "chago", true},
		{ConditionalNotEquals, []interface{}{}, "chago", true},
		{ConditionalEndsWith, []interface{}{"pastry", "co"}, "kwong pastry", true},
		{ConditionalEndsWith, []interface{}{"pastry", "co"}, "char-siu", false},
		{ConditionalStartsWith, []interface{}{"kwong", "omu"}, "omu&co", true},
		{ConditionalStartsWith, []interface{}{"kwong", "omu"}, "tofu", false},
		// compared with ANY value
		{ConditionalLess, []interface{}{"juad", "orm"}, "ling", true},
		{ConditionalLess, []interface{}{"juad", "orm"}, "uni", false},
		{ConditionalLessEquals, []interface{}{"juad", "orm"}, "orm", true},
		{ConditionalGreater, []interface{}{"juad", "orm"}, "ling", true},
		{ConditionalGreater, []interface{}{"juad", "orm"}, "fiona", false},
		{ConditionalGreaterEquals, []interface{}{"juad", "orm"}, "juad", true},
		{ConditionalGreater, []interface{}{"a", "b"}, "A", false},
		{ConditionalIncludes, []interface{}{"pastry", "siu"}, "char-siu", true},
		{ConditionalIncludes, []interface{}{"pastry", "siu"}, "tofu", false},
		{ConditionalExcludes, []interface{}{"pastry", "siu"}, "tofu", true},
		{ConditionalExcludes, []interface{}{"pastry", "siu"}, "char-siu", false},
		{ConditionalExcludes, []interface{}{}, "tofu", true},
		{ConditionalRegex, []interface{}{"^(ling|orm)$"}, "orm", true},
		{ConditionalRegex, []interface{}{"wonder"}, "always wonder", true},
		{ConditionalRegex, []interface{}{"^silent"}, "keep silent", false},
		{ConditionalRegex, []interface{}{"("}, "(", false},
		// ECMAScript regular expressions: lookaround, and \d and \b as in JavaScript
		{ConditionalRegex, []interface{}{"kwong(?= pastry)"}, "kwong pastry", true},
		{ConditionalRegex, []interface{}{"(?<=omu&)co"}, "omu&co", true},
		{ConditionalRegex, []interface{}{"(?<!lingling )kwong"}, "lingling kwong", false},
		{ConditionalRegex, []interface{}{`\bsilent\b`}, "keep silent", true},
		{ConditionalRegex, []interface{}{`\d{2}`}, "๒๘", false},
		{ConditionalEquals, []interface{}{"หลิงหลิง"}, "หลิงหลิง", true},
		// values that aren't strings are compared as JavaScript writes them
		{ConditionalEquals, []interface{}{28.0, true}, "28", true},
		{ConditionalEquals, []interface{}{"true"}, true, true},
		{ConditionalEquals, []interface{}{nil, "uni"}, "uni", true},
		{ConditionalEquals, []interface{}{""}, "", true},
	} {
		result, err := String(c.conditional, c.options, c.value)
		assert.NoError(t, err)
		assert.Equal(t, c.result, result, "%s %v against %#v", c.conditional, c.options, c.value)
	}
}

// js_conversions.string_compare: UTF-16 code unit order, which puts a character above U+FFFF (a surrogate pair)
// before one from U+E000 to U+FFFF, where UTF-8 byte order puts it after.
func TestStringsCompareByUTF16CodeUnit(t *testing.T) {
	assert.Equal(t, -1, compareStrings("😀", "Ａ"))
	assert.Equal(t, 1, compareStrings("Ａ", "😀"))
	assert.Equal(t, -1, compareStrings("A", "a"))
	assert.Equal(t, 0, compareStrings("鄺玲玲", "鄺玲玲"))
	assert.Equal(t, -1, compareStrings("ling", "lingling"))
}

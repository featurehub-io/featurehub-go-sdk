package strategies

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// rollout-strategies.yaml matchers.SEMANTIC_VERSION: semver-compare on the first three parts, ANY value.
func TestSemanticVersion(t *testing.T) {
	for _, c := range []struct {
		conditional string
		options     []interface{}
		value       interface{}
		result      bool
	}{
		{ConditionalEquals, []interface{}{"1.0.0", "2.0.0"}, "1.0.0", true},
		{ConditionalEquals, []interface{}{"1.0.0", "2.0.0"}, "3.0.0", false},
		{ConditionalEquals, []interface{}{"1.2"}, "1.2", true},
		{ConditionalEquals, []interface{}{"1.2.3"}, "1.2.3-beta", false},
		{ConditionalIncludes, []interface{}{"2.3", "1.2.3"}, "1.2.3", true},
		// ANY unequal: with two values almost always true
		{ConditionalNotEquals, []interface{}{"1.10.0", "1.2.0"}, "1.10.0", true},
		{ConditionalNotEquals, []interface{}{"1.10.0"}, "1.10.0", false},
		{ConditionalExcludes, []interface{}{"3.0.0", "2.0.0"}, "3.0.0", true},
		{ConditionalLess, []interface{}{"3.0.0", "2.0.0"}, "10.0.0", false},
		{ConditionalLess, []interface{}{"5.0.0", "4.0.0"}, "4.5.0", true},
		{ConditionalLess, []interface{}{"5.0.0", "4.0.0"}, "5.0.0", false},
		{ConditionalLessEquals, []interface{}{"5.0.0", "4.0.0"}, "5.0.0", true},
		{ConditionalGreater, []interface{}{"3.0.0", "2.0.0"}, "10.0.0", true},
		{ConditionalGreater, []interface{}{"5.5.5", "6.16.6"}, "6.6.6", true},
		{ConditionalGreater, []interface{}{"5.0.0", "4.0.0"}, "3.2.0", false},
		{ConditionalGreaterEquals, []interface{}{"5.0.0", "4.0.0"}, "4.0.0", true},
		{ConditionalGreaterEquals, []interface{}{"2.0.0"}, "2.0", false}, // a missing part is NaN, which a number beats
		{ConditionalGreater, []interface{}{"1.9.0"}, "1.10.0", true},
		{ConditionalGreater, []interface{}{"0x1.0.0"}, "2.0.0", true},
		{ConditionalStartsWith, []interface{}{"1.2"}, "1.2.5", false},
		{ConditionalEndsWith, []interface{}{"2.5"}, "1.2.5", false},
		{ConditionalRegex, []interface{}{"1\\..*"}, "1.2.5", false},
	} {
		result, err := SemanticVersion(c.conditional, c.options, c.value)
		assert.NoError(t, err)
		assert.Equal(t, c.result, result, "%s %v against %#v", c.conditional, c.options, c.value)
	}
}

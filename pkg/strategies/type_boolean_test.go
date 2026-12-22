package strategies

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// rollout-strategies.yaml matchers.BOOLEAN: only the first boolean value counts, and anything but a boolean, or "true"
// or "false" in any case, is not one: supplied, it never matches, and as a value it is ignored.
func TestBoolean(t *testing.T) {
	for _, c := range []struct {
		conditional string
		options     []interface{}
		value       interface{}
		result      bool
	}{
		{ConditionalEquals, []interface{}{true}, true, true},
		{ConditionalEquals, []interface{}{true}, false, false},
		{ConditionalNotEquals, []interface{}{true}, false, true},
		{ConditionalNotEquals, []interface{}{true}, true, false},
		{ConditionalEquals, []interface{}{"true"}, "true", true},
		{ConditionalEquals, []interface{}{false}, "x", false},
		{ConditionalNotEquals, []interface{}{true}, "yes", false},
		{ConditionalEquals, []interface{}{false}, 0, false},
		{ConditionalEquals, []interface{}{true}, " true", false},
		{ConditionalEquals, []interface{}{true}, "TRUE", true},
		{ConditionalNotEquals, []interface{}{true}, "False", true},
		{ConditionalEquals, []interface{}{true}, "1", false},
		{ConditionalEquals, []interface{}{"True"}, false, false},
		{ConditionalEquals, []interface{}{"yes", 1, "True"}, true, true},
		{ConditionalNotEquals, []interface{}{"yes"}, true, false},
		{ConditionalEquals, []interface{}{nil, true, false}, true, true},
		{ConditionalEquals, []interface{}{false, true}, true, false},
		{ConditionalEquals, []interface{}{}, true, false},
		{ConditionalNotEquals, []interface{}{}, true, false},
		{ConditionalGreater, []interface{}{"true"}, "true", false},
		{ConditionalIncludes, []interface{}{true}, true, false},
	} {
		result, err := Boolean(c.conditional, c.options, c.value)
		assert.NoError(t, err)
		assert.Equal(t, c.result, result, "%s %v against %#v", c.conditional, c.options, c.value)
	}
}

package strategies

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// rollout-strategies.yaml matchers.BOOLEAN: only the first value counts, and anything but true or "true" is false.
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
		{ConditionalEquals, []interface{}{false}, "x", true},
		{ConditionalEquals, []interface{}{true}, "TRUE", false},
		{ConditionalEquals, []interface{}{true}, "1", false},
		{ConditionalEquals, []interface{}{"True"}, false, true},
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

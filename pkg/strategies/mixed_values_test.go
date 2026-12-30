package strategies

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
)

// rollout-strategies.yaml matchers.mixed_ip_vectors: an invalid block among valid ones, in both orders.
func TestIPAddressWithAnInvalidBlockAmongTheValues(t *testing.T) {
	for _, v := range []struct {
		conditional string
		values      []any
		supplied    string
		result      bool
	}{
		{ConditionalEquals, []any{"2001:db8::/32", "10.0.0.0/8"}, "10.1.1.1", true},
		{ConditionalIncludes, []any{"10.0.0.0/33", "10.0.0.0/8"}, "10.1.1.1", true},
		{ConditionalEquals, []any{"2001:db8::/32", "10.0.0.0/8"}, "8.8.8.8", false},
		{ConditionalNotEquals, []any{"2001:db8::/32", "10.0.0.0/8"}, "8.8.8.8", false},
		{ConditionalExcludes, []any{"10.0.0.0/33", "10.0.0.0/8"}, "8.8.8.8", false},
	} {
		for range 2 {
			matched, err := IPAddress(v.conditional, v.values, v.supplied)
			assert.NoError(t, err)
			assert.Equal(t, v.result, matched, "%s %v %s", v.conditional, v.values, v.supplied)
			slices.Reverse(v.values)
		}
	}
}

// rollout-strategies.yaml matchers.mixed_regex_vectors: an invalid pattern never stops the others matching.
func TestRegexWithAnInvalidPatternAmongTheValues(t *testing.T) {
	for _, v := range []struct {
		values   []any
		supplied string
		result   bool
	}{
		{[]any{"a++", "^orm$"}, "orm", true},
		{[]any{"(", "^orm$"}, "orm", true},
		{[]any{"[z-a]", "^orm$"}, "ling", false},
	} {
		for range 2 {
			matched, err := String(ConditionalRegex, v.values, v.supplied)
			assert.NoError(t, err)
			assert.Equal(t, v.result, matched, "%v %s", v.values, v.supplied)
			slices.Reverse(v.values)
		}
	}
}

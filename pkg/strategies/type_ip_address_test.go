package strategies

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// rollout-strategies.yaml matchers.IP_ADDRESS: IPv4 blocks as the netmask npm package reads them.
func TestIPAddress(t *testing.T) {
	for _, c := range []struct {
		conditional string
		options     []interface{}
		value       interface{}
		result      bool
	}{
		{ConditionalEquals, []interface{}{"1.2.3.4"}, "1.2.3.4", true},
		{ConditionalEquals, []interface{}{"1.2.3.4"}, "5.6.7.8", false},
		{ConditionalNotEquals, []interface{}{"1.2.3.4", "5.6.7.8"}, "1.2.3.4", false},
		{ConditionalNotEquals, []interface{}{"1.2.3.4"}, "5.6.7.8", true},
		{ConditionalExcludes, []interface{}{"10.2.0.0/24"}, "1.3.3.4/32", true},
		{ConditionalExcludes, []interface{}{"10.0.0.0/16"}, "10.1.1.6/32", true},
		{ConditionalExcludes, []interface{}{"10.1.0.0/16"}, "10.1.1.6/32", false},
		{ConditionalIncludes, []interface{}{"10.0.0.0/16"}, "10.1.1.6", false},
		{ConditionalIncludes, []interface{}{"10.1.0.0/16"}, "10.1.1.6", true},
		{ConditionalIncludes, []interface{}{"10.1.0.0/16"}, "10.1.2.0/24", true},
		{ConditionalIncludes, []interface{}{"10.0.0.0/24", "192.168.0.0/16"}, "192.168.0.0/24", true},
		{ConditionalIncludes, []interface{}{"172.16.0.0/255.240.0.0"}, "172.31.255.255", true},
		{ConditionalIncludes, []interface{}{"172.16.0.0/255.240.0.0"}, "172.32.0.0", false},
		{ConditionalIncludes, []interface{}{"10.0.0.0/8"}, "0x0a.0.0.1", true},
		{ConditionalIncludes, []interface{}{"10.0.0.0/8"}, "010.0.0.1", false},
		{ConditionalIncludes, []interface{}{"10.0.0.0/8"}, "10.1", true},
		{ConditionalIncludes, []interface{}{"10.0.0.0/8"}, "167772161", true},
		{ConditionalIncludes, []interface{}{"0.0.0.0/0"}, "203.0.113.9", true},
		// an invalid block or address, or IPv6, never matches, NOT_EQUALS and EXCLUDES included
		{ConditionalIncludes, []interface{}{"10.0.0.0/33"}, "10.0.0.1", false},
		{ConditionalNotEquals, []interface{}{"10.0.0.0/33"}, "10.0.0.1", false},
		{ConditionalExcludes, []interface{}{"10.0.0.0/8"}, "::1", false},
		{ConditionalExcludes, []interface{}{"10.0.0.0/8"}, "10.0.0.256", false},
		{ConditionalNotEquals, []interface{}{}, "::1", false},
		{ConditionalNotEquals, []interface{}{}, "10.0.0.1", true},
		{ConditionalEquals, []interface{}{"10.0.0.0/8"}, 10, false},
		{ConditionalStartsWith, []interface{}{"10."}, "10.0.0.1", false},
	} {
		result, err := IPAddress(c.conditional, c.options, c.value)
		assert.NoError(t, err)
		assert.Equal(t, c.result, result, "%s %v against %#v", c.conditional, c.options, c.value)
	}
}

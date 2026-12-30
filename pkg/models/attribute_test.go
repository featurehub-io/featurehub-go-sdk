package models

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAttributeIsTheCustomValueThenTheField(t *testing.T) {
	context := &Context{Userkey: "ling", Country: "thailand", Custom: map[string]interface{}{
		"shop": "omu&co", "country": []string{"thailand", "nz"}, "missing": nil,
	}}

	for name, want := range map[string]interface{}{
		"userkey": "ling", "UserKey": "ling", "shop": "omu&co", "country": []string{"thailand", "nz"},
	} {
		value, ok := context.Attribute(name)
		assert.True(t, ok, name)
		assert.Equal(t, want, value, name)
	}
	for _, name := range []string{"session", "device", "missing", "Shop"} {
		_, ok := context.Attribute(name)
		assert.False(t, ok, "%s is absent (an empty field or a nil value)", name)
	}
	var none *Context
	_, ok := none.Attribute("userkey")
	assert.False(t, ok)
}

// rollout-strategies.yaml algorithm.percentage_key_for vectors (and JavaScript truthiness):
func TestPercentageKeyParts(t *testing.T) {
	for _, c := range []struct {
		context *Context
		names   []string
		key     string
	}{
		{&Context{Country: "nz", Device: "mobile"}, []string{"country", "device"}, "nz$mobile"},
		{&Context{Device: "mobile"}, []string{"country", "device"}, "<none>$mobile"},
		{&Context{Custom: map[string]interface{}{"country": 0}}, []string{"country"}, "<none>"},
		{&Context{Custom: map[string]interface{}{"country": []interface{}{"a", "b"}}}, []string{"country"}, "a,b"},
		{&Context{Custom: map[string]interface{}{"shop": false}}, []string{"shop"}, "<none>"},
		{&Context{Custom: map[string]interface{}{"shop": math.NaN()}}, []string{"shop"}, "<none>"},
		{&Context{Custom: map[string]interface{}{"shop": ""}}, []string{"shop"}, "<none>"},
		{&Context{Custom: map[string]interface{}{"age": 28.0, "fwend": true}}, []string{"age", "fwend"}, "28$true"},
		{&Context{Custom: map[string]interface{}{"shop": []string{}}}, []string{"shop"}, ""},
	} {
		names := c.names
		assert.Equal(t, c.key, Strategies{}.percentageKey(c.context, &names), "%v", c.names)
	}
	assert.Equal(t, "session-1", Strategies{}.percentageKey(&Context{Userkey: "ling", Session: "session-1"}, nil),
		"the default key is the session, then the user key")
}

package strategies

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
)

type numericTest struct {
	err     bool
	options []interface{}
	result  bool
	value   interface{}
}

func TestNumberTypeAssertion(t *testing.T) {

	// Run numeric comparisons against a set of pre-defined tests and expected results:
	for _, numericComparisonTest := range []numericTest{
		{
			// option values that are not numbers are ignored, leaving none to equal:
			options: []interface{}{"string", false},
			value:   123,
		},
		{
			// a supplied value that is not a number never matches:
			options: []interface{}{55.123},
			value:   "string",
		},
		{
			// float32 has less precision than the float64 option:
			options: []interface{}{55.123},
			result:  false,
			value:   float32(55.123),
		},
		{
			options: []interface{}{55.123},
			result:  true,
			value:   float64(55.123),
		},
		{
			options: []interface{}{float64(55)},
			result:  true,
			value:   int(55),
		},
		{
			options: []interface{}{float64(55)},
			result:  true,
			value:   int8(55),
		},
		{
			options: []interface{}{float64(5555)},
			result:  true,
			value:   int16(5555),
		},
		{
			options: []interface{}{float64(712312315)},
			result:  true,
			value:   int32(712312315),
		},
		{
			options: []interface{}{float64(7511111131232331231)},
			result:  true,
			value:   int64(7511111131232331231),
		},
		{
			options: []interface{}{float64(55)},
			result:  true,
			value:   uint(55),
		},
		{
			options: []interface{}{float64(55)},
			result:  true,
			value:   uint8(55),
		},
		{
			options: []interface{}{float64(5555)},
			result:  true,
			value:   uint16(5555),
		},
		{
			options: []interface{}{float64(712312315)},
			result:  true,
			value:   uint32(712312315),
		},
		{
			options: []interface{}{float64(7511111131232331231)},
			result:  true,
			value:   uint64(7511111131232331231),
		},
	} {
		ok, err := Number(ConditionalEquals, numericComparisonTest.options, numericComparisonTest.value)
		assert.Equal(t, numericComparisonTest.result, ok, "Value of type %s", reflect.TypeOf(numericComparisonTest.value))
		if numericComparisonTest.err {
			assert.Error(t, err)
		} else {
			assert.NoError(t, err)
		}
	}
}

// GREATER, LESS and the like are true if the supplied number compares so with ANY value
// (rollout-strategies.yaml matchers.NUMBER):
func TestNumberComparesWithAnyValue(t *testing.T) {
	options := []interface{}{1.2, 1.4}
	for _, c := range []struct {
		conditional string
		value       float64
		result      bool
	}{
		{ConditionalEquals, 1.2, true}, {ConditionalEquals, 1.3, false},
		{ConditionalNotEquals, 1.2, false}, {ConditionalNotEquals, 1.3, true},
		{ConditionalLess, 1.1, true}, {ConditionalLess, 1.3, true}, {ConditionalLess, 1.4, false},
		{ConditionalLessEquals, 1.4, true}, {ConditionalLessEquals, 1.5, false},
		{ConditionalGreater, 1.1, false}, {ConditionalGreater, 1.3, true}, {ConditionalGreater, 1.2, false},
		{ConditionalGreaterEquals, 1.2, true}, {ConditionalGreaterEquals, 1.1, false},
	} {
		result, err := Number(c.conditional, options, c.value)
		assert.NoError(t, err)
		assert.Equal(t, c.result, result, "%s %v against %v", c.conditional, options, c.value)
	}
}

// INCLUDES, EXCLUDES, STARTS_WITH, ENDS_WITH and REGEX are string conditionals on the number as JavaScript writes
// it:
func TestNumberStringConditionals(t *testing.T) {
	for _, c := range []struct {
		conditional string
		options     []interface{}
		value       interface{}
		result      bool
	}{
		{ConditionalStartsWith, []interface{}{1.0, 2.0}, "100.0", true},
		{ConditionalEndsWith, []interface{}{"28"}, 1028, true},
		{ConditionalIncludes, []interface{}{2.0}, 1.25, true},
		{ConditionalIncludes, []interface{}{1.2, 1.4}, 1.3, false},
		{ConditionalExcludes, []interface{}{1.2, 1.4}, 1.2, false},
		{ConditionalExcludes, []interface{}{1.2, 1.4}, 1.3, true},
		{ConditionalRegex, []interface{}{"7"}, 28, false},
	} {
		result, err := Number(c.conditional, c.options, c.value)
		assert.NoError(t, err)
		assert.Equal(t, c.result, result, "%s %v against %#v", c.conditional, c.options, c.value)
	}
}

// The protocol's js_conversions.strict_number vectors (rollout-strategies.yaml):
func TestStrictNumber(t *testing.T) {
	for _, valid := range []string{"0", "12", "-5", "+7", "007", "2.5", "-0.5", "100.0"} {
		_, ok := StrictNumber(valid)
		assert.True(t, ok, "%q is a number", valid)
	}
	for _, invalid := range []string{"12abc", "1e3", "0x10", ".5", "-.5", "5.", " 3", "3 ", "1,000", "Infinity", "NaN", ""} {
		_, ok := StrictNumber(invalid)
		assert.False(t, ok, "%q is not a number", invalid)
	}
	for _, notNumber := range []interface{}{true, nil, math.NaN(), math.Inf(1), []string{"1"}} {
		_, ok := StrictNumber(notNumber)
		assert.False(t, ok, "%v is not a number", notNumber)
	}
	n, ok := StrictNumber(json.Number("28"))
	assert.True(t, ok)
	assert.Equal(t, 28.0, n)
	_, ok = StrictNumber(json.Number("1e3"))
	assert.False(t, ok)
}

// The protocol's NUMBER matcher examples that strict_number changed (rollout-strategies.yaml matchers.examples):
func TestNumberIsStrict(t *testing.T) {
	cases := []struct {
		conditional string
		options     []interface{}
		value       interface{}
		result      bool
	}{
		{ConditionalGreater, []interface{}{float64(10)}, "12abc", false},
		{ConditionalEquals, []interface{}{float64(1000)}, "1e3", false},
		{ConditionalEquals, []interface{}{"1e3"}, 1000, false},
		{ConditionalNotEquals, []interface{}{float64(1), float64(2)}, "abc", false},
		{ConditionalExcludes, []interface{}{float64(1)}, "abc", false},
		{ConditionalEquals, []interface{}{float64(28)}, "28", true},
		{ConditionalEquals, []interface{}{"28"}, 28, true},
		// no option is a number, so nothing is equal to one:
		{ConditionalNotEquals, []interface{}{"1e3", nil}, 1000, true},
		{ConditionalExcludes, []interface{}{"abc"}, 5, true},
	}
	for _, c := range cases {
		result, err := Number(c.conditional, c.options, c.value)
		assert.NoError(t, err)
		assert.Equal(t, c.result, result, "%s %v against %#v", c.conditional, c.options, c.value)
	}
}

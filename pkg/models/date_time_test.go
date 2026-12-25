package models

import (
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/strategies"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func clockAt(t *testing.T, value string) time.Time {
	t.Helper()
	clock, ok := strategies.ParseISODateTime(value)
	require.True(t, ok, value)
	return clock
}

// fhubWhenActive was withdrawn (rollout-strategies.yaml 1.3.0): an attribute of that name, in any case, is an
// ordinary one, matched against the context by its type, and its type is not ignored:
func TestFhubWhenActiveIsAnOrdinaryAttribute(t *testing.T) {
	attribute := &StrategyAttribute{ID: "a1", FieldName: "FHUBWHENACTIVE", Type: "STRING", Conditional: "EQUALS", Values: []interface{}{"2026-12-01T09:00:00Z"}}
	strategy := Strategies{{ID: "s1", Value: true, Attributes: []*StrategyAttribute{attribute}}}

	assert.Nil(t, strategy.MatchAt(&Context{Country: "nz"}, "fv1", clockAt(t, "2026-12-01T09:00:00Z")),
		"the clock is at the time, but the context has no such attribute")
	assert.NotNil(t, strategy.MatchAt(&Context{Custom: map[string]interface{}{"FHUBWHENACTIVE": "2026-12-01T09:00:00Z"}}, "fv1", clockAt(t, "2020-01-01T00:00:00Z")),
		"the context's value is compared, not the clock")
}

// rollout-strategies.yaml matchers.utc_vectors, run with the machine in a time zone other than UTC:
func TestDateTimesWithoutAnOffsetAreUTC(t *testing.T) {
	local := time.Local
	time.Local = time.FixedZone("ICT", 7*3600) // Khon Kaen
	t.Cleanup(func() { time.Local = local })

	for _, vector := range []struct {
		attributeType, conditional string
		values                     []interface{}
		supplied                   interface{}
		result                     bool
	}{
		{"DATETIME", "EQUALS", []interface{}{"2021-05-05T10:00:00Z"}, "2021-05-05T10:00:00", true},
		{"DATETIME", "EQUALS", []interface{}{"2021-05-05T10:00:00"}, "2021-05-05T10:00:00Z", true},
		{"DATETIME", "GREATER", []interface{}{"2021-05-05T10:00:00Z"}, "2021-05-05T10:00:01.5", true},
		{"DATE", "EQUALS", []interface{}{"2020-06-15"}, "2020-06-15T23:30:00", true},
		{"DATETIME", "EQUALS", []interface{}{"2021-05-05T10:00:00Z"}, "2021-05-05 10:00:00Z", false},
		{"DATE", "EQUALS", []interface{}{"2020-06-15"}, 1592179200000, false},
		{"DATETIME", "EQUALS", []interface{}{"2021-05-05T10:00:00Z"}, "2021-05-05T17:00:00+07:00", true},
		{"DATE", "EQUALS", []interface{}{"2020-06-15"}, time.Date(2020, 6, 16, 2, 0, 0, 0, time.FixedZone("ICT", 7*3600)), true},
	} {
		attribute := &StrategyAttribute{ID: "a", FieldName: "launch", Type: vector.attributeType, Conditional: vector.conditional, Values: vector.values}
		strategy := Strategies{{ID: "s", Attributes: []*StrategyAttribute{attribute}}}
		matched := strategy.MatchAt(&Context{Custom: map[string]interface{}{"launch": vector.supplied}}, "fv1", time.Now()) != nil
		assert.Equal(t, vector.result, matched, "%s %s %v against %v", vector.attributeType, vector.conditional, vector.values, vector.supplied)
	}
}

// A DATE or DATETIME the context doesn't supply is the clock's (rollout-strategies.yaml attributes_match):
func TestAnAbsentDateIsNow(t *testing.T) {
	expires := &StrategyAttribute{ID: "a", FieldName: "expires", Type: "DATETIME", Conditional: "LESS", Values: []interface{}{"2026-12-01T09:00:00Z"}}
	strategy := Strategies{{ID: "s", Attributes: []*StrategyAttribute{expires}}}
	assert.NotNil(t, strategy.MatchAt(&Context{}, "fv1", clockAt(t, "2026-12-01T08:59:59Z")))
	assert.Nil(t, strategy.MatchAt(&Context{}, "fv1", clockAt(t, "2026-12-01T09:00:00Z")))
}

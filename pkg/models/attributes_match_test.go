package models

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// A list the context supplies (rollout-strategies.yaml algorithm.attributes_match): any element matches, but
// NOT_EQUALS and EXCLUDES need every one, and an element that isn't of the attribute's type is dropped.
func TestAttributesMatchLists(t *testing.T) {
	type list = []interface{}
	for _, c := range []struct {
		attributeType, conditional string
		values, supplied           list
		result                     bool
	}{
		// the specification's vectors
		{"STRING", "EXCLUDES", list{"admin"}, list{"admin", "viewer"}, false},
		{"STRING", "EXCLUDES", list{"admin"}, list{"viewer", "editor"}, true},
		{"STRING", "NOT_EQUALS", list{"nz"}, list{"au", "nz"}, false},
		{"STRING", "EQUALS", list{"nz"}, list{"au", "nz"}, true},
		{"STRING", "EXCLUDES", list{"admin"}, list{}, false},
		{"NUMBER", "EQUALS", list{5.0}, list{"abc", 5}, true},
		{"NUMBER", "NOT_EQUALS", list{5.0}, list{"abc", 5}, false},
		{"NUMBER", "NOT_EQUALS", list{5.0}, list{"abc", 6}, true},
		{"NUMBER", "NOT_EQUALS", list{5.0}, list{"abc"}, false},
		{"NUMBER", "EXCLUDES", list{5.0}, list{6, 7}, false},
		{"SEMANTIC_VERSION", "EXCLUDES", list{"^1.0.0"}, list{"2.0.0", "1.5.0"}, false},
		{"SEMANTIC_VERSION", "EXCLUDES", list{"^1.0.0"}, list{"2.0.0", "x.y"}, true},
		{"BOOLEAN", "NOT_EQUALS", list{true}, list{false, true}, false},
		{"BOOLEAN", "NOT_EQUALS", list{}, list{false}, false},
		{"DATE", "EQUALS", list{"2020-06-15"}, list{"bogus"}, false},
		{"DATE", "NOT_EQUALS", list{"2020-06-15"}, list{"bogus", "2020-06-16"}, true},
		{"IP_ADDRESS", "NOT_EQUALS", list{"10.0.0.0/8"}, list{"192.168.1.1", "10.1.2.3"}, false},
		{"IP_ADDRESS", "EXCLUDES", list{"10.0.0.0/8"}, list{"::1", "192.168.1.1"}, true},
		// and others
		{"STRING", "EXCLUDES", list{"tofu"}, list{nil, "char-siu"}, true},
		{"STRING", "NOT_EQUALS", list{"หลิงหลิง"}, list{nil}, false},
		{"BOOLEAN", "NOT_EQUALS", list{true}, list{"juad", "FALSE"}, true},
		{"DATE", "NOT_EQUALS", list{"2020-06-15"}, list{"bogus"}, false},
		{"FWEND", "NOT_EQUALS", list{"ling"}, list{"orm"}, false},
	} {
		attribute := &StrategyAttribute{ID: "a", FieldName: "roles", Type: c.attributeType, Conditional: c.conditional, Values: c.values}
		strategy := Strategies{{ID: "s", Attributes: []*StrategyAttribute{attribute}}}
		matched := strategy.MatchAt(&Context{Custom: map[string]interface{}{"roles": c.supplied}}, "fv1", time.Now()) != nil
		assert.Equal(t, c.result, matched, "%s %s %v against %v", c.attributeType, c.conditional, c.values, c.supplied)
	}
}

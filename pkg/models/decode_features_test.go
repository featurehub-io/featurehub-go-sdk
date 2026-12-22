package models

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rollout-strategies.yaml matchers.unknown, from the features' JSON: an attribute of a type this SDK doesn't know (or
// none) never matches, and neither the feature nor its other strategies are lost.
func TestAFeatureWithAnUnknownAttributeTypeIsKept(t *testing.T) {
	for _, attributeType := range []string{`"type":"FWEND",`, `"type":null,`, ``} {
		for _, conditional := range []string{"EQUALS", "NOT_EQUALS", "EXCLUDES", "KEEP_SILENT"} {
			features, err := DecodeFeatures([]byte(`[{"id":"f1","key":"kwong-pastry","version":1,"type":"STRING","value":"tofu","strategies":[
				{"id":"s1","value":"no","attributes":[{` + attributeType + `"conditional":"` + conditional + `","fieldName":"userkey","values":["orm"]}]},
				{"id":"s2","value":"char-siu","attributes":[{"type":"STRING","conditional":"EQUALS","fieldName":"userkey","values":["ling"]}]}]}]`))
			require.NoError(t, err)
			require.Len(t, features, 1)
			assert.Equal(t, "tofu", features[0].Value)
			matched := features[0].Strategies.MatchAt(&Context{Userkey: "ling"}, features[0].ID, time.Now())
			require.NotNil(t, matched)
			assert.Equal(t, "s2", matched.ID)
			assert.Nil(t, features[0].Strategies.MatchAt(&Context{Userkey: "fiona"}, features[0].ID, time.Now()))
		}
	}
}

package models

import (
	"encoding/json"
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

// The protocol's version-not-a-number: a feature whose version is not a number is skipped, and the others are applied.
func TestAFeatureWhoseVersionIsNotANumberIsSkipped(t *testing.T) {
	for _, version := range []string{`"kwong"`, `"5"`, `""`, `true`, `{}`, `[5]`, `null`, `1e400`, `1e300`} {
		t.Run(version, func(t *testing.T) {
			orm := `{"id":"f2","key":"orm","type":"STRING","value":"kwong","version":` + version + `}`
			ling := `{"id":"f1","key":"ling","type":"STRING","value":"orm","version":2}`
			features, err := DecodeFeatures([]byte(`[` + orm + `,` + ling + `]`))
			require.NoError(t, err)
			require.Len(t, features, 1)
			assert.Equal(t, "ling", features[0].Key)

			var environment FeatureEnvironmentCollection
			require.NoError(t, json.Unmarshal([]byte(`{"id":"env","features":[`+orm+`,`+ling+`]}`), &environment))
			assert.Len(t, environment.Features, 1)

			feature, err := DecodeFeature([]byte(orm))
			require.NoError(t, err)
			assert.Nil(t, feature)

			_, err = DecodeFeatureSnapshot([]byte(`[` + orm + `,` + ling + `]`))
			assert.Error(t, err, "in a snapshot it is a format error")
		})
	}
	features, err := DecodeFeatures([]byte(`[{"id":"f1","key":"ling","type":"STRING","version":2.9}]`))
	require.NoError(t, err)
	require.Len(t, features, 1)
	assert.EqualValues(t, 2, features[0].Version)
}

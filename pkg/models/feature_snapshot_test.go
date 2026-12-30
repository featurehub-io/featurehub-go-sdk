package models

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// the test vectors from the feature snapshot protocol (encoding.sha.test_vectors):
func TestComputeSHAVectors(t *testing.T) {
	for _, tc := range []struct {
		features []*FeatureState
		sha      string
	}{
		{nil, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
		{[]*FeatureState{{ID: "only", Version: 0}}, "03a55f20ac287349c236160cf813e321e0084e7c2cdef7cabf43374a85a971a8"},
		{[]*FeatureState{
			{ID: "f3c1a2b4-1d2e-4c5b-9a8b-7c6d5e4f3a2b", Version: 3},
			{ID: "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d", Version: 12},
			{ID: "a0000000-0000-4000-8000-000000000000", Version: 1},
		}, "ffef4b48076b58be67b0abe8baa76b13915242208613701a2d3a8328e3eb4ef1"},
		{[]*FeatureState{{ID: "f1", Version: 2}, {ID: "f2", Version: 1}}, "90efe21f27585227b23a9782d8aabd8b5139cda839df1a0b8b60fe4c6673c9fd"},
	} {
		assert.Equal(t, tc.sha, ComputeSHA(tc.features))
	}
	assert.Equal(t, `"90efe21f27585227b23a9782d8aabd8b5139cda839df1a0b8b60fe4c6673c9fd"`, ETag("90efe21f27585227b23a9782d8aabd8b5139cda839df1a0b8b60fe4c6673c9fd"))
}

func TestFeatureStateEncoding(t *testing.T) {
	encoded, err := json.Marshal(&FeatureState{ID: "f1", Key: "ling", Version: 0, Type: TypeBoolean, Value: false})
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"f1","key":"ling","l":false,"version":0,"type":"BOOLEAN","value":false}`, string(encoded),
		"id, key, l, version and type are always written; the empty optional fields are not")

	encoded, err = json.Marshal(&FeatureState{ID: "f2", Key: "orm", Version: 2, Type: TypeString, Value: "green", StrategyID: new("nz"),
		Properties: map[string]string{"shop": "omu&co"}, EnvironmentID: "env", Locked: true})
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"f2","key":"orm","l":true,"version":2,"type":"STRING","value":"green","v":"nz","fp":{"shop":"omu&co"},"environmentId":"env"}`, string(encoded))
}

func TestFeatureStateDecodesAnyVersionNumber(t *testing.T) {
	var fs FeatureState
	require.NoError(t, json.Unmarshal([]byte(`{"id":"f1","key":"kwong","version":3.0,"type":"NUMBER","value":1.5,"v":"s1","unknown":true}`), &fs))
	assert.Equal(t, int64(3), fs.Version, "a JSON number is truncated to an integer")
	assert.Equal(t, "s1", *fs.StrategyID)
	assert.Equal(t, 1.5, fs.Value)

	assert.Error(t, json.Unmarshal([]byte(`{"id":"f1","key":"kwong","version":"three","type":"NUMBER"}`), &fs))
}

func TestDecodeFeatureSnapshot(t *testing.T) {
	features := `[{"id":"f1","key":"FEATURE_STRING","l":false,"version":2,"type":"STRING","value":"green","v":"nz","environmentId":"env"},` +
		`{"id":"f2","key":"FEATURE_TITLE_TO_UPPERCASE","l":false,"version":1,"type":"BOOLEAN","value":true,"environmentId":"env"}]`
	const sha = "90efe21f27585227b23a9782d8aabd8b5139cda839df1a0b8b60fe4c6673c9fd"

	withSHA, err := DecodeFeatureSnapshot([]byte(`{"sha":"given","features":` + features + `}`))
	require.NoError(t, err)
	assert.Equal(t, "given", withSHA.SHA)
	require.Len(t, withSHA.Features, 2)
	assert.Equal(t, "nz", *withSHA.Features[0].StrategyID)

	withoutSHA, err := DecodeFeatureSnapshot([]byte(`{"sha":42,"features":` + features + `}`))
	require.NoError(t, err)
	assert.Empty(t, withoutSHA.SHA, "a sha that is not a string is no sha: none is computed")

	bare, err := DecodeFeatureSnapshot([]byte(features))
	require.NoError(t, err)
	assert.Empty(t, bare.SHA, "a bare list has no sha")

	// round trip
	encoded, err := json.Marshal(bare)
	require.NoError(t, err)
	decoded, err := DecodeFeatureSnapshot(encoded)
	require.NoError(t, err)
	assert.Equal(t, bare, decoded)

	for _, bad := range []string{``, `null`, `42`, `<html></html>`, `{"sha":"x"}`, `{"features":{}}`, `[{"id":"f1"}]`, `[{"id":"f1","key":"k","version":1,"type":"DATE"}]`, `[{"id":"f1","key":"k","type":"STRING"}]`, `[{"id":"f1","key":"k","version":null,"type":"STRING"}]`, `{"features":[`} {
		_, err := DecodeFeatureSnapshot([]byte(bad))
		assert.Error(t, err, bad)
	}
}

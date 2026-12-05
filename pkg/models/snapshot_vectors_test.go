package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var snapshotFeatures = []*FeatureState{{ID: "f1", Version: 2}, {ID: "f2", Version: 1}}

// The feature snapshot protocol's encoding.snapshot_sha.test_vectors:
func TestSnapshotSHAVectors(t *testing.T) {
	for _, vector := range []struct {
		features  []*FeatureState
		evaluated bool
		context   *Context
		sha       string
	}{
		{snapshotFeatures, true, &Context{}, "2eb34db18f7d62cee6c8dd3aa234034598a667982b8d9831bee7bba2c4c33852"},
		{snapshotFeatures, false, nil, "e17b012d96433267fa3dc02316845226adbdb7d82bcb69f987617f178be3f482"},
		{snapshotFeatures, true, &Context{Country: "nz"}, "5da6ce2616ad4cb03d94d3308a7557f2805d2de9624a63985ab267e449641876"},
		{snapshotFeatures, true, &Context{Userkey: "fred", Country: "nz"}, "cb242c4861543ab43fff289ca2bb66b28e379bea6498e139b4f31b76f28e3f25"},
		{snapshotFeatures, true, &Context{Custom: map[string]interface{}{"shop": []string{"a&b", "c d"}}}, "24cccad437b2d0f6ec32a627612c0186aed1d5642522c8fcdc2ae607cc2394b4"},
		{snapshotFeatures, true, &Context{Custom: map[string]interface{}{"city": "Zürich", "greeting": "สวัสดี"}}, "c735f8a7f7147bdb607d0c7c84e837fbe5b586150a05a2bd24b84e715e4a7936"},
		{nil, true, &Context{Userkey: "fred"}, "fa72395ce672552717d0f1124c506bee7489dfc1b08e0e68c7a13bb19ed3687a"},
		{nil, true, &Context{}, "47b4f8c61e15e70436a1debf458dfa0a7d6450d96e8ab384e461f47a6addee8d"},
		{snapshotFeatures, true, &Context{Userkey: "fred", Custom: map[string]interface{}{"empty": []string{}, "gone": nil}}, "75d6c29325aa18ac5255ca4b4d1513249d2d9dc74c5f494dc893884aa87def88"},
	} {
		header := ""
		if vector.context != nil {
			header = vector.context.GenerateHeader()
		}
		assert.Equal(t, vector.sha, SnapshotSHA(vector.features, vector.evaluated, header), header)
	}
}

// The feature snapshot protocol's encoding.etag: the sha in quotes, for both forms, with no clock part (2.1.0):
func TestSnapshotETagIsTheSHAInQuotes(t *testing.T) {
	const nz = "5da6ce2616ad4cb03d94d3308a7557f2805d2de9624a63985ab267e449641876"
	assert.Equal(t, `"`+nz+`"`, ETag(SnapshotSHA(snapshotFeatures, true, "country=nz")))
	assert.Equal(t, `"e17b012d96433267fa3dc02316845226adbdb7d82bcb69f987617f178be3f482"`, ETag(SnapshotSHA(snapshotFeatures, false, "")))
}

// A snapshot without a sha has none: a reader never computes one (encoding.feature_snapshot.decoding):
func TestDecodingASnapshotComputesNoSHA(t *testing.T) {
	for _, body := range []string{`{"features":[{"id":"f1","key":"juad","version":1,"type":"BOOLEAN"}]}`, `[{"id":"f1","key":"juad","version":1,"type":"BOOLEAN"}]`} {
		snapshot, err := DecodeFeatureSnapshot([]byte(body))
		require.NoError(t, err)
		assert.Empty(t, snapshot.SHA, body)
	}
}

package models

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The protocol's edge-stale and edge-stale-config-ignored:
func TestAnyEdgeStaleValueIsStale(t *testing.T) {
	for data, stale := range map[string]bool{
		`{"edge.stale":true}`: true, `{"edge.stale":false}`: true, `{"edge.stale":null}`: true, `{"edge.stale":"x"}`: true,
		`{}`: false, `{"stale":true}`: false, `null`: false,
	} {
		event := ConfigEvent{}
		assert.NoError(t, json.Unmarshal([]byte(data), &event))
		assert.Equal(t, stale, event.EdgeStale, data)
	}
	assert.Error(t, json.Unmarshal([]byte(`["edge.stale"]`), &ConfigEvent{}))
}

package models

import (
	"encoding/json"

	"github.com/featurehub-io/featurehub-go-sdk/v2/internal/safe"
)

// ConfigEvent defines model for a FeatureHub config event.
type ConfigEvent struct {
	EdgeStale bool `json:"edge.stale,omitempty"` // The edge server has become stale
}

// UnmarshalJSON reads a config event, a JSON object: an edge.stale key means stale whatever its value (false and null
// included).
func (e *ConfigEvent) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return safe.Error(err)
	}
	_, e.EdgeStale = fields["edge.stale"]
	return nil
}

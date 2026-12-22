package models

import (
	"encoding/json"
	"math"
	"time"
)

// FeatureEnvironmentCollection represents a collection of features for a single environment,
// as returned by the FeatureHub REST polling endpoint.
type FeatureEnvironmentCollection struct {
	ID       string          `json:"id"`
	Features []*FeatureState `json:"features,omitempty"`
	// PollInterval is the polling interval, in whole seconds, the server wants for this environment (Edge OpenAPI
	// 1.2.0, sent to sdk_version 2): any JSON value, as one that isn't a whole number is ignored rather than failing
	// the whole response. See ServerPollInterval.
	PollInterval any `json:"pollInterval,omitempty"`
}

// UnmarshalJSON leaves out features that aren't valid (see DecodeFeatures); null features are none.
func (c *FeatureEnvironmentCollection) UnmarshalJSON(data []byte) error {
	type plain FeatureEnvironmentCollection
	var decoded struct {
		plain
		Features json.RawMessage `json:"features"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*c = FeatureEnvironmentCollection(decoded.plain)
	if len(decoded.Features) == 0 || string(decoded.Features) == "null" {
		return nil
	}
	features, err := DecodeFeatures(decoded.Features)
	c.Features = features
	return err
}

// ServerPollInterval is the polling interval the environments ask for (the protocol's
// featurehub_edge.polling.poll_interval): the smallest of their pollIntervals that is a whole number of seconds
// and at least floor, or false if none is (absent, null, not a whole number, or below floor: ignored, not raised).
func ServerPollInterval(environments []*FeatureEnvironmentCollection, floor time.Duration) (time.Duration, bool) {
	var smallest time.Duration
	found := false
	for _, environment := range environments {
		if environment == nil {
			continue
		}
		seconds, ok := environment.PollInterval.(float64)
		if !ok || seconds != math.Trunc(seconds) || seconds > math.MaxInt32 {
			continue
		}
		interval := time.Duration(seconds) * time.Second
		if interval < floor {
			continue
		}
		if !found || interval < smallest {
			smallest, found = interval, true
		}
	}
	return smallest, found
}
